package qpdf_test

// Go only: qpdf never outlives its time, its request or the app, never fills the memory or the disk, and a copy that
// lost something is no copy.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/qpdf"
)

func write(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// standIn is a shell script in qpdf's place.
func standIn(t *testing.T, script string) string {
	t.Helper()
	path := write(t, "qpdf", []byte("#!/bin/sh\n"+script+"\n"))
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func prepare(t *testing.T, r *qpdf.Runner, data []byte) (int, error) {
	t.Helper()
	return r.Prepare(t.Context(), write(t, "in.pdf", data), filepath.Join(t.TempDir(), "out.pdf"))
}

func TestPrepareAndMerge(t *testing.T) {
	r, dir := &qpdf.Runner{}, t.TempDir()
	var parts []string
	for i, data := range [][]byte{apitest.Pages(2), apitest.Encrypted(t, apitest.Pages(3), "", "owner")} {
		part := filepath.Join(dir, strconv.Itoa(i)+".pdf")
		pages, err := r.Prepare(t.Context(), write(t, "in.pdf", data), part)
		if err != nil || pages != i+2 {
			t.Fatal(pages, err)
		}
		parts = append(parts, part)
	}
	all := filepath.Join(dir, "all.pdf")
	if err := r.Merge(t.Context(), all, parts); err != nil {
		t.Fatal(err)
	}
	if pages, err := r.Pages(t.Context(), all); err != nil || pages != 5 {
		t.Error(pages, err)
	}
}

func TestALockedFileNeedsAPassword(t *testing.T) {
	if _, err := prepare(t, &qpdf.Runner{}, apitest.Encrypted(t, apitest.Pages(1), "secret", "owner")); !errors.Is(err, qpdf.ErrPassword) {
		t.Error(err)
	}
}

// Older programs and scanners lock with RC4 or AES-128: locked against editing only, they open.
func TestOldEncryptions(t *testing.T) {
	for _, bits := range [][]string{{"--bits=40"}, {"--bits=128", "--use-aes=n"}, {"--bits=128", "--use-aes=y"}} {
		args := append([]string{"--allow-weak-crypto", "--encrypt", "--user-password=", "--owner-password=o"}, bits...)
		data := apitest.Qpdf(t, apitest.Pages(2), append(args, "--")...)
		if pages, err := prepare(t, &qpdf.Runner{}, data); err != nil || pages != 2 {
			t.Errorf("%v: %d %v", bits, pages, err)
		}
	}
}

// The page tree's /Count is not what counts: the pages that are there are.
func TestAWrongCountOfThePageTree(t *testing.T) {
	for _, count := range []string{"/Count 1 ", "/Count 9 "} {
		data := []byte(strings.Replace(string(apitest.Pages(3)), "/Count 3 ", count, 1))
		if pages, err := prepare(t, &qpdf.Runner{}, data); err != nil || pages != 3 {
			t.Errorf("%s: %d %v", count, pages, err)
		}
	}
}

// A disk that is full: the real qpdf writes a cut-off file, says nothing and exits 0. Here the writes fail the same
// way, at a file size limit whose signal is ignored.
func TestAFullDiskIsNoFaultOfTheFile(t *testing.T) {
	r := &qpdf.Runner{Command: standIn(t, `trap '' XFSZ; exec qpdf "$@"`), MaxOutput: 600}
	if pages, err := prepare(t, r, apitest.Pages(3)); !errors.Is(err, qpdf.ErrFailed) || errors.Is(err, qpdf.ErrUnreadable) {
		t.Errorf("the copy: %d pages, %v", pages, err)
	}
	out := filepath.Join(t.TempDir(), "out.pdf")
	if err := r.Merge(t.Context(), out, []string{write(t, "a.pdf", apitest.Pages(3))}); !errors.Is(err, qpdf.ErrFailed) {
		t.Errorf("the merge: %v", err)
	}
}

func TestWhoseFaultItIs(t *testing.T) {
	for script, want := range map[string]error{
		`echo "WARNING: x" >&2; echo "qpdf: x.pdf: unable to find trailer" >&2; exit 2`: qpdf.ErrUnreadable,
		`echo "qpdf: /x.pdf: invalid password" >&2; exit 2`:                             qpdf.ErrPassword,
		`echo "qpdf: std::bad_alloc" >&2; exit 2`:                                       qpdf.ErrFailed,
		`echo "qpdf: open /x.pdf: Permission denied" >&2; exit 2`:                       qpdf.ErrFailed,
		`echo "qpdf: x: Too many open files" >&2; exit 2`:                               qpdf.ErrFailed,
		`echo "qpdf: write: No space left on device" >&2; exit 2`:                       qpdf.ErrFailed,
		`kill -KILL $$`: qpdf.ErrFailed,
		`exit 1`:        qpdf.ErrFailed,
		`exit 0`:        qpdf.ErrFailed, // nothing written
	} {
		if _, err := prepare(t, &qpdf.Runner{Command: standIn(t, script)}, apitest.Pages(1)); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", script, err, want)
		}
	}
}

// qpdf goes on where one object doesn't fit into its memory, or can't be read from the disk: it makes it nothing, says
// so in a warning and succeeds. The page it belonged to would be blank.
func TestAWarningOfTheMachineIsNoSuccess(t *testing.T) {
	for _, warning := range []string{
		"WARNING: $src: object 20/0: error reading object: std::bad_alloc",
		"WARNING: $src (object 5 0, offset 9): error reading object: Input/output error",
		"WARNING: $src (offset 276): read 128 bytes",
	} {
		r := &qpdf.Runner{Command: standIn(t, warns(warning))}
		if pages, err := prepare(t, r, apitest.Pages(2)); !errors.Is(err, qpdf.ErrFailed) {
			t.Errorf("%s: %d pages, %v", warning, pages, err)
		}
		out := filepath.Join(t.TempDir(), "out.pdf")
		if err := r.Merge(t.Context(), out, []string{write(t, "a.pdf", apitest.Pages(1))}); !errors.Is(err, qpdf.ErrFailed) {
			t.Errorf("the merge, %s: %v", warning, err)
		}
	}
}

// qpdf gives up where what it can't do without can't be read from the disk; that is not the file's fault.
func TestAReadErrorThatEndsQpdf(t *testing.T) {
	const says = `echo "qpdf: $src: read 1024 bytes" >&2; exit 2`
	r := &qpdf.Runner{Command: standIn(t, `eval "src=\${$(($#-1))}"; `+says)}
	if pages, err := prepare(t, r, apitest.Pages(2)); !errors.Is(err, qpdf.ErrFailed) {
		t.Errorf("%d pages, %v", pages, err)
	}
	r = &qpdf.Runner{Command: standIn(t, `eval "src=\${$(($#-2))}"; `+says)}
	out := filepath.Join(t.TempDir(), "out.pdf")
	if err := r.Merge(t.Context(), out, []string{write(t, "a.pdf", apitest.Pages(1))}); !errors.Is(err, qpdf.ErrFailed) {
		t.Errorf("the merge: %v", err)
	}
}

// warns runs the real qpdf and then, where it writes, says the warning; $src is the file it reads.
func warns(warning string) string {
	return `case "$*" in *--show-pages*) exec qpdf "$@" ;; esac
eval "src=\${$(($#-1))}"
case "$*" in *--empty*) eval "src=\${$(($#-2))}" ;; esac
qpdf "$@"; echo "` + warning + `" >&2; exit 3`
}

// What a file says of itself, or is called, is not qpdf's word on the machine. qpdf quotes names of a file as they are,
// line ends and all.
func TestAFileCantSayThatTheMachineFailed(t *testing.T) {
	for _, name := range []string{
		"std::bad_alloc", "a:#20Input#2foutput#20error", "a#0aqpdf:#20std::bad_alloc#0ab",
		"a#0aqpdf:#20open#20x#0ab", "a#0aWARNING:#20x:#20Too#20many#20open#20files#0ab",
	} {
		objects := apitest.Document("eins")
		objects[1] = strings.Replace(objects[1], ">>", "/"+name+" 1 /"+name+" 2 >>", 1)
		data := apitest.Objects(objects)
		if pages, err := prepare(t, &qpdf.Runner{}, data); err != nil || pages != 1 {
			t.Errorf("%s: %d pages, %v", name, pages, err)
		}
		// The same where qpdf gives up on the file: that stays the file's fault
		objects[2] = "<< /Type /Pages /Count 1 >>"
		objects[1] = strings.Replace(objects[1], "/Pages 2 0 R", "/Pages 99 0 R", 1)
		if _, err := prepare(t, &qpdf.Runner{}, apitest.Objects(objects)); !errors.Is(err, qpdf.ErrUnreadable) {
			t.Errorf("%s, broken: %v", name, err)
		}
	}
	path := write(t, "std::bad_alloc: Input output error.pdf", apitest.Pages(1))
	if pages, err := (&qpdf.Runner{}).Prepare(t.Context(), path, filepath.Join(t.TempDir(), "out.pdf")); err != nil || pages != 1 {
		t.Error(pages, err)
	}
}

// damaged are PDFs that qpdf would hand on with blank pages: the table of objects made anew, and what was in an object
// stream, or a page's content, is gone.
func TestATableMadeAnew(t *testing.T) {
	texts := []string{"eins", "zwei", "drei"}
	objects := apitest.Qpdf(t, apitest.PDF(texts...), "--object-streams=generate")
	plain := string(apitest.PDF(texts...))
	// One byte less, there: every offset behind it is wrong, and qpdf hands on three pages of which one says nothing
	const damaged = 804
	at := strings.Index(string(objects), "stream\n") + damaged
	for name, data := range map[string][]byte{
		"object streams, one byte missing": append(append([]byte{}, objects[:at]...), objects[at+1:]...),
		"an object that is not found":      []byte(strings.Replace(plain, "\n7 0 obj", "\n7 0 obx", 1)),
		"a key that is none":               []byte(strings.Replace(plain, "/Contents 7", "\x00Contents 7", 1)),
		"a key without its value":          []byte(strings.Replace(plain, "/Contents 7 0 R", "/Contents 7 0 R /X", 1)),
		"a stream without its end": []byte(strings.Replace(strings.Replace(plain, "endstream", "endstrea", 1),
			"startxref\n", "startxref\n9", 1)),
		"an object without its end": []byte(strings.Replace(plain, "endobj\n3 0 obj", "endobj3 0 obj", 1)),
	} {
		if pages, err := prepare(t, &qpdf.Runner{}, data); !errors.Is(err, qpdf.ErrUnreadable) {
			t.Errorf("%s: %d pages, %v", name, pages, err)
		}
	}
	behind := append(append([]byte{}, objects...), strings.Repeat("x", 5000)...)
	if pages, err := prepare(t, &qpdf.Runner{}, behind); err != nil || pages != 3 {
		t.Errorf("object streams with text behind the end: %d pages, %v", pages, err)
	}
	// The name of the object streams, written with #xx
	hidden := []byte(strings.Replace(string(objects), "/ObjStm", "/Obj#53tm", 1))
	at = strings.Index(string(hidden), "stream\n") + damaged
	if pages, err := prepare(t, &qpdf.Runner{}, append(hidden[:at:at], hidden[at+1:]...)); !errors.Is(err, qpdf.ErrUnreadable) {
		t.Errorf("a hidden name: %d pages, %v", pages, err)
	}
}

// What qpdf would repair by leaving a page or its content out is not read.
func TestADamagedFileThatLosesSomething(t *testing.T) {
	full := apitest.Pages(3)
	text := string(full)
	objects := apitest.Document("a", "b", "c")
	delete(objects, 6) // the second page
	cases := map[string][]byte{
		"a page that is missing": apitest.Objects(objects),
		"a page that is garbled": []byte(strings.Replace(text, "6 0 obj\n<< /Type /Page", "6 0 obj\n<< /Ty$$ %%%((", 1)),
		"a page out of place":    []byte(strings.Replace(text, "\n6 0 obj", "\n6 0 obx", 1)),
		"junk":                   []byte("%PDF-1.4 kaputt"),
		"empty":                  {},
		"no pages":               apitest.Pages(0),
	}
	// Cut off anywhere behind the header: no %%EOF, or an earlier revision's
	for _, share := range []int{3, 5, 7, 9} {
		cases["cut at "+strconv.Itoa(share)+"0 %"] = full[:len(full)*share/10]
	}
	// An earlier revision's %%EOF stands before the cut
	cases["cut behind a %%EOF"] = append([]byte("%PDF-1.7\n%%EOF\n"), full[9:len(full)*7/10]...)
	for name, data := range cases {
		if pages, err := prepare(t, &qpdf.Runner{}, data); !errors.Is(err, qpdf.ErrUnreadable) && !(err == nil && pages == 0) {
			t.Errorf("%s: %d pages, %v", name, pages, err)
		}
	}
}

// Harmless damage is repaired: a lost table of the objects' places.
func TestADamagedFileThatLosesNothing(t *testing.T) {
	data := []byte(strings.Replace(string(apitest.Pages(3)), "startxref\n", "startxref\n9", 1))
	if pages, err := prepare(t, &qpdf.Runner{}, data); err != nil || pages != 3 {
		t.Error(pages, err)
	}
}

func TestTimeOutputAndDiskAreBounded(t *testing.T) {
	start := time.Now()
	for name, r := range map[string]*qpdf.Runner{
		"sleeps":            {Command: standIn(t, "exec sleep 60"), Timeout: 200 * time.Millisecond},
		"talks endlessly":   {Command: standIn(t, "exec yes"), Timeout: time.Minute, MaxOutput: 1 << 16},
		"writes endlessly":  {Command: standIn(t, `for last; do :; done; exec yes > "$last"`), Timeout: time.Minute, MaxOutput: 1 << 16},
		"warns and crashes": {Command: standIn(t, "kill -SEGV $$"), Timeout: time.Minute},
	} {
		out := filepath.Join(t.TempDir(), "out.pdf")
		if err := r.Merge(t.Context(), out, []string{write(t, "a.pdf", apitest.Pages(1))}); !errors.Is(err, qpdf.ErrFailed) {
			t.Errorf("%s: %v", name, err)
		}
		if info, err := os.Stat(out); err == nil && info.Size() > 1<<16 {
			t.Errorf("%s: %d bytes written", name, info.Size())
		}
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Error(took)
	}
	// Its address space is bounded, and the files it writes
	seen := filepath.Join(t.TempDir(), "limits")
	r := &qpdf.Runner{Command: standIn(t, "cat /proc/$$/limits > "+seen)}
	// It writes nothing
	if err := r.Merge(t.Context(), "/nowhere", []string{"/nothing"}); !errors.Is(err, qpdf.ErrFailed) {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(seen)
	for _, limit := range []string{"Max address space", "Max file size"} {
		_, after, _ := strings.Cut(string(raw), limit)
		if fields := strings.Fields(after); len(fields) == 0 || fields[0] != "536870912" {
			t.Errorf("%s: %v", limit, fields)
		}
	}
}

func TestQpdfGetsNoSecrets(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "invented-key")
	t.Setenv("INBOUND_SECRET", "invented-secret")
	seen := filepath.Join(t.TempDir(), "env")
	r := &qpdf.Runner{Command: standIn(t, `tr '\0' '\n' < /proc/$$/environ > `+seen)}
	if err := r.Merge(t.Context(), "/nowhere", []string{"/nothing"}); !errors.Is(err, qpdf.ErrFailed) {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(seen)
	var names []string
	for _, line := range strings.Fields(string(raw)) {
		name, _, _ := strings.Cut(line, "=")
		names = append(names, name)
	}
	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{"HOME", "LANG", "PATH"}) {
		t.Errorf("%v %v", names, err)
	}
}

func waitForPID(t *testing.T, file string) int {
	t.Helper()
	for range 500 {
		raw, err := os.ReadFile(file)
		if pid, errNumber := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && errNumber == nil {
			return pid
		}
		time.Sleep(10 * time.Millisecond) // another process: no channel tells
	}
	t.Fatal("the tool never started")
	return 0
}

func gone(t *testing.T, pid int) {
	t.Helper()
	for range 500 {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if _, after, _ := strings.Cut(string(stat), ") "); err != nil || strings.HasPrefix(after, "Z") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("process %d is still there", pid)
}

func TestOneAtATimeAndAWaiterMayLeave(t *testing.T) {
	started := filepath.Join(t.TempDir(), "pid")
	r := &qpdf.Runner{Command: standIn(t, "echo $$ >> "+started+"; exec sleep 60"), Timeout: time.Minute}
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() { first <- r.Merge(ctx, "/nowhere", []string{"/nothing"}) }()
	pid := waitForPID(t, started)
	waiting, leave := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer leave()
	if err := r.Merge(waiting, "/nowhere", []string{"/nothing"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the second ran beside the first: %v", err)
	}
	if raw, err := os.ReadFile(started); err != nil || len(strings.Fields(string(raw))) != 1 {
		t.Errorf("started %q %v", raw, err)
	}
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	gone(t, pid)
}

func TestStopKillsWhatRunsAndStartsNothingMore(t *testing.T) {
	started := filepath.Join(t.TempDir(), "pid")
	r := &qpdf.Runner{Command: standIn(t, "sleep 60 & echo $! > "+started+"; wait"), Timeout: time.Minute}
	done := make(chan error, 1)
	go func() { done <- r.Merge(t.Context(), "/nowhere", []string{"/nothing"}) }()
	pid := waitForPID(t, started)
	r.Stop()
	gone(t, pid)
	if err := <-done; err == nil || errors.Is(err, qpdf.ErrUnreadable) {
		t.Error(err)
	}
	if err := r.Merge(t.Context(), "/nowhere", []string{"/nothing"}); err == nil {
		t.Error("ran after the stop")
	}
}
