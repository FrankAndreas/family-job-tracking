// Package qpdf runs qpdf, which decrypts and merges the dossier's PDFs, one short process at a time: a broken or hostile
// file can't take the app down, and the memory goes back when the process ends. Each runs in a process group of its
// own, with a time limit, limits on its memory and on the files it writes, and an environment without the app's
// secrets. qpdf can't read from stdin: it gets the file's absolute path and writes to a file. Every path starts with
// "/", so none is taken for an option, and no argument starts with "@" (qpdf reads arguments from such a file).
//
// From the budget's backend-go, c6e67bc (internal/pdf).
package qpdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultTimeout = 30 * time.Second
	// defaultOutput is the largest file qpdf may write.
	defaultOutput = 512 << 20
	// maxMemory is qpdf's address space.
	maxMemory = 512 << 20
	// maxSaid is the most that is kept of what qpdf says on stdout.
	maxSaid = 8 << 20
)

var (
	// ErrPassword: the file needs a password.
	ErrPassword = errors.New("qpdf: the file needs a password")
	// ErrUnreadable: qpdf can't read the file, not whole, or not within its limits.
	ErrUnreadable = errors.New("qpdf: unreadable")
	errStopped    = errors.New("qpdf: the app is stopping")
)

// Runner runs qpdf. The zero value has the usual limits.
type Runner struct {
	// Command is the qpdf to run ("": the one of the PATH); a test gives a stand-in.
	Command string
	// Timeout is how long one run may take (0: 30 s), MaxOutput the largest file it may write (0: 512 MiB).
	Timeout   time.Duration
	MaxOutput int64

	mu      sync.Mutex
	running map[int]bool // process groups
	stopped bool
}

// slot is held while qpdf runs: one at a time, on a small machine.
var slot = make(chan struct{}, 1)

// Stop kills every run, and no further one starts.
func (r *Runner) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	for group := range r.running {
		kill(group)
	}
}

func kill(group int) { _ = syscall.Kill(-group, syscall.SIGKILL) }

// Prepare writes a copy of the PDF at src to dst, decrypted when the empty password opens it, and counts the pages that
// are in it. ErrPassword when it needs a password; ErrUnreadable when it can't be read, or only with something lost.
func (r *Runner) Prepare(ctx context.Context, src, dst string) (int, error) {
	src, err := filepath.Abs(src)
	if err != nil {
		return 0, err
	}
	if dst, err = filepath.Abs(dst); err != nil {
		return 0, err
	}
	// pypdf refuses a file without an end, which is one that was cut off
	if ok, err := ended(src); err != nil || !ok {
		return 0, errors.Join(ErrUnreadable, err)
	}
	// 0: a password is needed; 2: not encrypted (or no PDF at all); 3: the empty password opens it
	_, code, err := r.run(ctx, []int{0, 2, 3}, "--requires-password", src)
	switch {
	case err != nil:
		return 0, err
	case code == 0:
		return 0, ErrPassword
	}
	if _, _, err := r.run(ctx, success, "--deterministic-id", "--decrypt", src, dst); err != nil {
		return 0, err
	}
	return r.Pages(ctx, dst)
}

// success are the codes of a run that did its work: 3 is success with warnings.
var success = []int{0, 3}

// Pages counts the pages of the PDF, by walking through them: what the file says of their number doesn't count.
func (r *Runner) Pages(ctx context.Context, path string) (int, error) {
	out, _, err := r.run(ctx, success, "--show-pages", path)
	if err != nil {
		return 0, err
	}
	pages := 0
	for line := range bytes.Lines(out) {
		if bytes.HasPrefix(line, []byte("page ")) {
			pages++
		}
	}
	return pages, nil
}

// Merge writes the pages of the parts, in their order, to dst. Bookmarks are not carried over.
func (r *Runner) Merge(ctx context.Context, dst string, parts []string) error {
	args := []string{"--deterministic-id", "--empty", "--pages"}
	for _, part := range parts {
		path, err := filepath.Abs(part)
		if err != nil {
			return err
		}
		args = append(args, path)
	}
	dst, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	_, _, err = r.run(ctx, success, append(args, "--", dst)...)
	return err
}

// ended tells whether the file has the "%%EOF" every PDF ends with, somewhere: what follows it doesn't matter.
func ended(path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false, err
	}
	// From the end: it is nearly always in the last block
	const block, marker = 64 << 10, "%%EOF"
	buf := make([]byte, block+len(marker)-1)
	for end := info.Size(); end > 0; end -= block {
		start := max(end-block, 0)
		n, err := file.ReadAt(buf[:min(int64(len(buf)), info.Size()-start)], start)
		if err != nil && err != io.EOF {
			return false, err
		}
		if bytes.Contains(buf[:n], []byte(marker)) {
			return true, nil
		}
	}
	return false, nil
}

// lost are qpdf's words for a page, or a page's content, that it left out to repair a file.
var lost = []string{
	"Pages tree includes non-dictionary object",
	"ignoring duplicate",
	"Loop detected in /Pages",
	"unexpected EOF",
	"treating stream as empty",
	"giving up on reading object",
}

// disk are the errors of the machine, not of the file.
var disk = []string{"No space left on device", "Disk quota exceeded", "Read-only file system", "Input/output error"}

// said reads what qpdf says on stderr, line by line, without keeping it: a damaged file can make it say much.
type said struct {
	line       []byte
	lost, disk bool
}

// Write implements io.Writer.
func (s *said) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		part, rest, whole := bytes.Cut(p, []byte("\n"))
		// A line of qpdf's is short; what it quotes of a file is cut
		s.line = append(s.line, part[:min(len(part), 4096-len(s.line))]...)
		if whole {
			s.look()
		}
		p = rest
	}
	return n, nil
}

func (s *said) look() {
	line := string(s.line)
	s.line = s.line[:0]
	for _, words := range lost {
		s.lost = s.lost || strings.Contains(line, words)
	}
	for _, words := range disk {
		s.disk = s.disk || strings.Contains(line, words)
	}
}

// limited keeps at most max bytes, and ends the run when it says more.
type limited struct {
	// Not embedded: io.Copy would take bytes.Buffer's ReadFrom, past Write and its limit
	buf  bytes.Buffer
	max  int64
	full func()
	over bool
}

// Write implements io.Writer.
func (l *limited) Write(p []byte) (int, error) {
	if int64(l.buf.Len()+len(p)) > l.max {
		l.over = true
		l.full()
		return 0, ErrUnreadable
	}
	return l.buf.Write(p)
}

// run is one run of qpdf, in the slot: it waits for it or leaves with ctx's error. An exit code that is not of ok, a
// limit that was hit and a warning of something lost are ErrUnreadable.
func (r *Runner) run(ctx context.Context, ok []int, args ...string) ([]byte, int, error) {
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	}
	defer func() { <-slot }()
	// A tool that isn't there is the app's mistake, not the file's
	command := r.Command
	if command == "" {
		command = "qpdf"
	}
	path, err := exec.LookPath(command)
	if err != nil {
		return nil, 0, fmt.Errorf("qpdf: %w", err)
	}
	timeout, most := r.Timeout, r.MaxOutput
	if timeout == 0 {
		timeout = defaultTimeout
	}
	if most == 0 {
		most = defaultOutput
	}
	limit, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(limit, "prlimit", append([]string{
		"--as=" + strconv.Itoa(maxMemory), "--fsize=" + strconv.FormatInt(most, 10), "--", path}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=/tmp"}
	cmd.Dir = "/"
	out := &limited{max: min(most, maxSaid), full: cancel}
	warned := &said{}
	cmd.Stdout, cmd.Stderr = out, warned
	// Pdeathsig: should the app die without a word, qpdf dies too
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { kill(cmd.Process.Pid); return nil }
	cmd.WaitDelay = time.Second
	// Pdeathsig fires when the thread that started the process ends: keep it
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := r.start(cmd); err != nil {
		return nil, 0, err
	}
	err = cmd.Wait()
	group := cmd.Process.Pid
	// Whatever the run left behind in its group goes too
	kill(group)
	r.mu.Lock()
	delete(r.running, group)
	stopped := r.stopped
	r.mu.Unlock()
	warned.look()
	code := cmd.ProcessState.ExitCode()
	switch {
	case stopped:
		return nil, code, errStopped
	case ctx.Err() != nil:
		return nil, code, ctx.Err()
	case out.over || limit.Err() != nil:
		return nil, code, ErrUnreadable
	case warned.disk:
		return nil, code, errors.New("qpdf: the disk can't be written or read")
	}
	for _, good := range ok {
		if code == good {
			if warned.lost {
				return nil, code, ErrUnreadable
			}
			// A wait for output that stayed open is no matter: qpdf itself succeeded
			return out.buf.Bytes(), code, nil
		}
	}
	// 2 is qpdf's "errors", -1 a signal: the memory or the file size limit, or a crash. Anything else is not qpdf's
	// word on the file (prlimit's own failure, say)
	if code == 2 || code == -1 {
		return nil, code, ErrUnreadable
	}
	return nil, code, fmt.Errorf("qpdf: exit %d: %w", code, err)
}

// start starts the run and notes it, so that Stop finds it.
func (r *Runner) start(cmd *exec.Cmd) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return errStopped
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("qpdf: %w", err)
	}
	if r.running == nil {
		r.running = map[int]bool{}
	}
	r.running[cmd.Process.Pid] = true
	return nil
}
