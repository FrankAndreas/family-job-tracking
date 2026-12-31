package export_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend/internal/export"
)

type exportTable struct {
	World   []string
	Files   []string
	Entries []string
	CSV     []struct{ Name, CSV string }
	Columns []struct {
		Table   string
		Columns []string
	}
}

func load(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err == nil {
		err = json.Unmarshal(raw, into)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exporter(w *apitest.World) *export.Exporter {
	return &export.Exporter{DB: w.DB, Dir: w.FilesDir, Zone: w.Settings.Zone}
}

func zipped(t *testing.T, e *export.Exporter) *zip.Reader {
	t.Helper()
	var out bytes.Buffer
	if err := e.Write(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil {
		t.Fatal(err)
	}
	return archive
}

func contents(t *testing.T, archive *zip.Reader) (names []string, content map[string]string) {
	t.Helper()
	content = map[string]string{}
	for _, file := range archive.File {
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		names, content[file.Name] = append(names, file.Name), string(raw)
	}
	return names, content
}

// The CSV files are Python's byte for byte, and the files folder is in it in the same order under the same names.
func TestExportIsPythons(t *testing.T) {
	var table exportTable
	load(t, "export.json", &table)
	w := apitest.New(t)
	// The start makes the settings row, which the statements bring themselves
	w.Exec("DELETE FROM settings")
	for _, statement := range table.World {
		w.Exec(statement)
	}
	for _, name := range table.Files {
		write(t, filepath.Join(w.FilesDir, name), "Inhalt von "+name+"\n")
	}
	if err := os.MkdirAll(filepath.Join(w.FilesDir, "leer"), 0o755); err != nil {
		t.Fatal(err)
	}
	archive := zipped(t, exporter(w))
	names, content := contents(t, archive)
	if !slices.Equal(names, table.Entries) {
		t.Errorf("entries %q, want %q", names, table.Entries)
	}
	for _, c := range table.CSV {
		if content[c.Name] != c.CSV {
			t.Errorf("%s:\n%q\nwant\n%q", c.Name, content[c.Name], c.CSV)
		}
	}
	for _, name := range table.Files {
		if content["files/"+name] != "Inhalt von "+name+"\n" {
			t.Errorf("%s: %q", name, content["files/"+name])
		}
	}
	// Umlauts open right: the name is marked as UTF-8
	for _, file := range archive.File {
		if file.Name == "files/apfel/ä Zürich.pdf" && (file.Flags&0x800 == 0 || file.Method != zip.Deflate) {
			t.Errorf("flags %x, method %d", file.Flags, file.Method)
		}
	}
}

// "Nachfassen ab" is the later of the snooze and the end of the follow-up period (10 days).
func TestTheOverviewKnowsTheSnooze(t *testing.T) {
	w := apitest.New(t)
	for i, until := range []any{nil, "2026-09-05", "2026-10-20"} {
		w.Exec(`INSERT INTO applications (id, company, position, location, contact_name, contact_email, contact_phone,
			posting_url, channel, notes, mail_tag, archived, created_at, snoozed_until)
			VALUES (?, 'Migros', '', '', '', '', '', '', 'email', '', ?, 0, '2026-09-01 08:00:00.000000', ?)`, i+1, strconv.Itoa(i), until)
		w.Exec(`INSERT INTO events (application_id, occurred_at, type, note, created_at)
			VALUES (?, '2026-09-01 08:00:00.000000', 'sent', '', '2026-09-01 08:00:00.000000')`, i+1)
	}
	_, content := contents(t, zipped(t, exporter(w)))
	var got []string
	for _, row := range strings.Split(strings.TrimSpace(content["uebersicht.csv"]), "\r\n")[1:] {
		got = append(got, strings.Split(row, ";")[8])
	}
	if want := []string{"11.09.2026", "11.09.2026", "20.10.2026"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// Every column of the schema is exported, or left out on purpose.
func TestNoColumnIsForgotten(t *testing.T) {
	var table exportTable
	load(t, "export.json", &table)
	columns := map[string][]string{}
	for _, c := range table.Columns {
		columns[c.Table] = c.Columns
	}
	var exported []string
	for _, found := range export.Tables {
		exported = append(exported, found.Name)
		var names []string
		for _, column := range found.Columns {
			names = append(names, column.Name)
		}
		if !reflect.DeepEqual(names, columns[found.Name]) {
			t.Errorf("%s: %v, Python has %v", found.Name, names, columns[found.Name])
		}
	}
	if len(exported) != len(columns) {
		t.Errorf("tables %v", exported)
	}
	w := apitest.New(t)
	rows, err := w.DB.Query(`SELECT m.name, p.name FROM sqlite_master m JOIN pragma_table_info(m.name) p
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' AND m.name != 'settings'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var name, column string
		if err := rows.Scan(&name, &column); err != nil {
			t.Fatal(err)
		}
		seen++
		if !slices.Contains(columns[name], column) && !export.LeftOut[column] {
			t.Errorf("%s.%s is neither exported nor left out", name, column)
		}
	}
	if seen < 50 {
		t.Errorf("%d columns", seen)
	}
}

// What a mail brings in isn't run as a formula by a spreadsheet program; numbers with a sign stay as they are.
func TestNoFormulas(t *testing.T) {
	for in, want := range map[string]string{
		"=1+1": "'=1+1", `=HYPERLINK("http://x")`: `"'=HYPERLINK(""http://x"")"`, "@SUM(A1)": "'@SUM(A1)", "+SUM(A1)": "'+SUM(A1)",
		"-1+cmd|x": "'-1+cmd|x", "\t=1": "'\t=1", "- angerufen": "'- angerufen",
		"+41 (0)79 123 45 67": "+41 (0)79 123 45 67", "-5": "-5", "a=1": "a=1", "": "",
	} {
		if got := export.CSV([]string{"h"}, [][]string{{"x", in}}); got != "\ufeffh\r\nx;"+want+"\r\n" {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestCellsAreTheCSVModules(t *testing.T) {
	var table struct {
		Rows []struct {
			Row []any
			CSV string
		}
		Sizes []struct {
			Size, KB int64
		}
	}
	load(t, "cells.json", &table)
	for _, c := range table.Rows {
		row := []string{}
		for _, value := range c.Row {
			switch v := value.(type) {
			case nil:
				row = append(row, "")
			case string:
				row = append(row, v)
			case bool:
				row = append(row, export.Bool(v))
			case float64:
				row = append(row, strconv.FormatFloat(math.Trunc(v), 'f', -1, 64))
			}
		}
		// A formula is made harmless here, which Python doesn't do (TestNoFormulas)
		if slices.ContainsFunc(row, func(s string) bool { return s != "" && strings.ContainsAny(s[:1], "=\t\r") }) {
			continue
		}
		if got := export.CSV([]string{"h;1", "h2"}, [][]string{row}); got != c.CSV {
			t.Errorf("%q: %q, want %q", c.Row, got, c.CSV)
		}
	}
	for _, c := range table.Sizes {
		if got := export.KiloBytes(c.Size); got != c.KB {
			t.Errorf("%d: %d, want %d", c.Size, got, c.KB)
		}
	}
}

// Links aren't followed out of the files folder, nor into a folder.
func TestExportStaysInTheFilesFolder(t *testing.T) {
	w := apitest.New(t)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	write(t, outside, "not the family's")
	write(t, filepath.Join(w.FilesDir, "a", "real.txt"), "inside")
	for link, target := range map[string]string{
		"out.txt": outside, "outdir": filepath.Dir(outside), "in.txt": "a/real.txt", "indir": "a",
		"dead": "nowhere", "loop": "loop",
	} {
		if err := os.Symlink(target, filepath.Join(w.FilesDir, link)); err != nil {
			t.Fatal(err)
		}
	}
	names, content := contents(t, zipped(t, exporter(w)))
	var files []string
	for _, name := range names {
		if strings.HasPrefix(name, "files/") {
			files = append(files, name)
		}
	}
	if !slices.Equal(files, []string{"files/a/real.txt", "files/in.txt"}) || content["files/in.txt"] != "inside" {
		t.Errorf("%v", files)
	}
}

func TestNoFilesFolder(t *testing.T) {
	w := apitest.New(t)
	names, _ := contents(t, zipped(t, exporter(w)))
	if len(names) != 11 {
		t.Errorf("%v", names)
	}
}

// A file from before 1980, which a ZIP can't date, is in it all the same.
func TestAnOldFileIsExported(t *testing.T) {
	w := apitest.New(t)
	path := filepath.Join(w.FilesDir, "old.txt")
	write(t, path, "x")
	old := time.Date(1970, 1, 2, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	archive := zipped(t, exporter(w))
	if last := archive.File[len(archive.File)-1]; last.Name != "files/old.txt" || last.Modified.Year() != 1980 {
		t.Errorf("%s %s", last.Name, last.Modified)
	}
}

// A folder that can't be read is an error: an export that lacks files without a word helps nobody.
func TestAFolderThatCannotBeReadStopsTheExport(t *testing.T) {
	w := apitest.New(t)
	closed := filepath.Join(w.FilesDir, "closed")
	write(t, filepath.Join(closed, "a.txt"), "x")
	for _, path := range []string{closed, filepath.Join(closed, "a.txt")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		if err := exporter(w).Write(t.Context(), io.Discard); err == nil {
			t.Errorf("%s: no error", path)
		}
		if err := os.Chmod(path, info.Mode()); err != nil {
			t.Fatal(err)
		}
	}
}
