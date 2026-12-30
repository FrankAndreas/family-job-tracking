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
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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
	// ErrUnreadable is the file's fault: qpdf can't read it, or only with something lost.
	ErrUnreadable = errors.New("qpdf: unreadable")
	// ErrFailed is not the file's fault: a limit of time, memory or output, the disk, a signal. Another try may work.
	ErrFailed  = errors.New("qpdf: the run failed")
	errStopped = errors.New("qpdf: the app is stopping")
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
// are in it. ErrPassword when it needs a password; ErrUnreadable when it can't be read, or only with something lost;
// ErrFailed when this run failed and the file may be fine.
func (r *Runner) Prepare(ctx context.Context, src, dst string) (int, error) {
	src, err := filepath.Abs(src)
	if err != nil {
		return 0, err
	}
	if dst, err = filepath.Abs(dst); err != nil {
		return 0, err
	}
	// pypdf refuses a file without an end, which is one that was cut off
	ok, err := ended(src)
	switch {
	case err != nil:
		return 0, ours("the file can't be read", err)
	case !ok:
		return 0, ErrUnreadable
	}
	// --stream-data=preserve: qpdf would make an empty stream an invalid compressed one, where Poppler stops
	_, warned, err := r.run(ctx, dst, "--deterministic-id", "--stream-data=preserve", "--decrypt", src, dst)
	if err != nil {
		return 0, err
	}
	// An object that doesn't end where it should, in a table made anew: it took the next one with it, a page's font say
	if warned.rebuilt && warned.endless {
		return 0, ErrUnreadable
	}
	// A table of the objects that qpdf had to make anew has no objects of object streams, whose pages come out blank.
	// Only text behind the file's end costs nothing.
	if warned.rebuilt && !(warned.trailing && !warned.other) {
		switch streams, err := hasObjectStreams(src); {
		case err != nil:
			return 0, ours("the file can't be read", err)
		case streams:
			return 0, ErrUnreadable
		}
	}
	return r.Pages(ctx, dst)
}

// ours is an ErrFailed with what it was; the path in an error of a file is left out.
func ours(what string, err error) error {
	var path *fs.PathError
	if errors.As(err, &path) {
		err = path.Err
	}
	return fmt.Errorf("%w: %s: %w", ErrFailed, what, err)
}

// objectStream is the name /ObjStm, also where its letters are written as #xx. The dictionary of an object stream is
// never itself inside a stream nor encrypted, so it stands in the file's bytes.
var objectStream = regexp.MustCompile(`/(O|#4[fF])(b|#62)(j|#6[aA])(S|#53)(t|#74)(m|#6[dD])`)

func hasObjectStreams(path string) (bool, error) {
	data, err := os.ReadFile(path)
	return objectStream.Match(data), err
}

// whole tells whether qpdf's output is all there: it writes "%%EOF" last, and says nothing and exits 0 when the disk
// is full.
func whole(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return ours("the output can't be read", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return ours("the output can't be read", err)
	}
	tail := make([]byte, min(info.Size(), 64))
	if _, err := file.ReadAt(tail, info.Size()-int64(len(tail))); err != nil && err != io.EOF {
		return ours("the output can't be read", err)
	}
	if !bytes.HasSuffix(bytes.TrimRight(tail, " \t\r\n"), []byte("%%EOF")) {
		return fmt.Errorf("%w: the output was cut off", ErrFailed)
	}
	return nil
}

// Pages counts the pages of the PDF, by walking through them: what the file says of their number doesn't count.
func (r *Runner) Pages(ctx context.Context, path string) (int, error) {
	out, _, err := r.run(ctx, "", "--show-pages", path)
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
	args := []string{"--deterministic-id", "--stream-data=preserve", "--empty", "--pages"}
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
	_, _, err = r.run(ctx, dst, append(args, "--", dst)...)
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
	"not found in file after regenerating cross reference table",
	// A damaged dictionary: what its last key stood for is dropped
	"using null as value for last key",
	// The same: a key that is none, and what belonged to it under another name
	"inserting key /QPDFFake",
}

// notTheFile are the errors of the machine and its limits.
var notTheFile = []string{
	"std::bad_alloc", "Cannot allocate memory", "out of memory", "Too many open files", "No space left on device",
	"Disk quota exceeded", "Read-only file system", "Input/output error",
}

// readFailed is how qpdf words a read that failed. A file that is only too short gets other words.
var readFailed = regexp.MustCompile(`: read [0-9]+ bytes$`)

// harmless are the lines of a table made anew only because text stands behind the file's end.
var harmless = []string{
	"file is damaged", "can't find startxref", "Attempting to reconstruct cross-reference table",
	"startxref was more than 1024 bytes before end of file", "operation succeeded with warnings",
}

// ofTheMachine tells whether a message, its file's path taken off, ends in one of those errors.
func ofTheMachine(message string) bool {
	return readFailed.MatchString(message) ||
		slices.ContainsFunc(notTheFile, func(words string) bool { return strings.HasSuffix(message, ": "+words) })
}

// said reads what qpdf says on stderr, line by line, without keeping it: a damaged file can make it say much.
type said struct {
	line []byte
	// paths are the files of the run, last the last line said
	paths []string
	last  string
	// lost: something was left out; machine: the failure isn't the file's; password: one is needed
	lost, machine, password bool
	// rebuilt: the table of the objects was made anew; trailing: much text stands behind its end; other: more was
	// wrong than that
	rebuilt, trailing, other bool
	// endless: an object or a stream without its end
	endless bool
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
	if line == "" {
		return
	}
	s.last = line
	has := func(words string) bool { return strings.Contains(line, words) }
	s.lost = s.lost || slices.ContainsFunc(lost, has)
	// qpdf quotes a file's names as they are, spaces and line ends and all: only a warning that names a file of this
	// run, which what is in a file doesn't know, and only its end count
	for _, path := range s.paths {
		if message, ok := strings.CutPrefix(line, "WARNING: "+path); ok &&
			(strings.HasPrefix(message, ":") || strings.HasPrefix(message, " (")) {
			s.machine = s.machine || ofTheMachine(message)
		}
	}
	s.password = s.password || strings.HasSuffix(line, ": invalid password")
	s.rebuilt = s.rebuilt || has("Attempting to reconstruct cross-reference table")
	s.trailing = s.trailing || has("startxref was more than 1024 bytes before end of file")
	s.other = s.other || !slices.ContainsFunc(harmless, has)
	s.endless = s.endless || has("expected endobj") || has("expected endstream")
}

// gaveUp tells whether the error qpdf ended with is the machine's: it is the last line it says. "qpdf: open <path>: ..."
// is a file of the app's that can't be opened.
func (s *said) gaveUp() bool {
	message, ok := strings.CutPrefix(s.last, "qpdf: ")
	for _, path := range s.paths {
		message = strings.ReplaceAll(message, path, "")
	}
	return ok && (strings.HasPrefix(message, "open ") || ofTheMachine(": "+message))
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
		return 0, ErrFailed
	}
	return l.buf.Write(p)
}

// run is one run of qpdf, in the slot: it waits for it or leaves with ctx's error. dst is the file it writes ("" for
// none), which must then be whole. A limit that was hit and the machine's failures are ErrFailed; qpdf's errors and a
// warning of something lost are ErrUnreadable.
func (r *Runner) run(ctx context.Context, dst string, args ...string) ([]byte, *said, error) {
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	defer func() { <-slot }()
	// A tool that isn't there is the app's mistake, not the file's
	command := r.Command
	if command == "" {
		command = "qpdf"
	}
	path, err := exec.LookPath(command)
	if err != nil {
		return nil, nil, fmt.Errorf("qpdf: %w", err)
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
	for _, arg := range args {
		if strings.HasPrefix(arg, "/") {
			warned.paths = append(warned.paths, arg)
		}
	}
	cmd.Stdout, cmd.Stderr = out, warned
	// Pdeathsig: should the app die without a word, qpdf dies too
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { kill(cmd.Process.Pid); return nil }
	cmd.WaitDelay = time.Second
	// Pdeathsig fires when the thread that started the process ends: keep it
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := r.start(cmd); err != nil {
		return nil, nil, err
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
		return nil, nil, errStopped
	case ctx.Err() != nil:
		return nil, nil, ctx.Err()
	case out.over:
		return nil, nil, fmt.Errorf("%w: it said too much", ErrFailed)
	case limit.Err() != nil:
		return nil, nil, fmt.Errorf("%w: it took too long", ErrFailed)
	}
	// 0 is success, 3 success with warnings
	if code == 0 || code == 3 {
		// First: what is cut off can't be judged
		if dst != "" {
			if err := whole(dst); err != nil {
				return nil, nil, err
			}
		}
		// Before what is lost: qpdf goes on without an object it had no memory for, or couldn't read
		if warned.machine {
			return nil, nil, fmt.Errorf("%w: a warning of the machine", ErrFailed)
		}
		if warned.lost {
			return nil, nil, ErrUnreadable
		}
		// A wait for output that stayed open is no matter: qpdf itself succeeded
		return out.buf.Bytes(), warned, nil
	}
	// 2 is qpdf's "errors", and its word on the file unless it names something else. -1 is a signal: the memory or
	// the file size limit, the system's kill, a crash. Anything else is prlimit's own failure, say
	switch {
	case code != 2 || warned.machine || warned.gaveUp():
		return nil, nil, fmt.Errorf("%w: exit %d: %w", ErrFailed, code, err)
	case warned.password:
		return nil, nil, ErrPassword
	}
	return nil, nil, ErrUnreadable
}

// start starts the run and notes it, so that Stop finds it.
func (r *Runner) start(cmd *exec.Cmd) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return errStopped
	}
	if err := cmd.Start(); err != nil {
		return ours("it can't be started", err)
	}
	if r.running == nil {
		r.running = map[int]bool{}
	}
	r.running[cmd.Process.Pid] = true
	return nil
}
