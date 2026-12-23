// Package files is files.py: the family's files in DATA_DIR/files, in folders and under names that read well in File
// Station. Paths are relative to that folder, with "/", as the database has them; no path leaves it.
//
// Two requests may store or move at once: a name is taken by creating its file exclusively, and counted up when it is
// there already.
package files

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

const (
	// inboxFolder keeps the files of unassigned e-mails until they are assigned to an application.
	inboxFolder = "_posteingang"
	// documentsFolder has the son's application documents, one subfolder per category.
	documentsFolder = "_unterlagen"
)

// Categories are the documents' categories in the order of the dossier (models.CATEGORY_ORDER); CategoryLabels their
// German names (models.CATEGORY_LABELS).
var (
	Categories     = []string{"letter", "cv", "report", "certificate", "other"}
	CategoryLabels = map[string]string{
		"letter": "Motivationsschreiben", "cv": "Lebenslauf", "report": "Zeugnis",
		"certificate": "Zertifikat/Test", "other": "Andere",
	}
)

// categoryFolders is models.CATEGORY_FOLDERS.
var categoryFolders = map[string]string{
	"letter": "motivationsschreiben", "cv": "lebenslauf", "report": "zeugnis", "certificate": "zertifikat",
	"other": "andere",
}

var (
	umlauts  = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "Ä", "Ae", "Ö", "Oe", "Ü", "Ue", "ß", "ss")
	others   = regexp.MustCompile(`[^A-Za-z0-9]+`)
	notInExt = regexp.MustCompile(`[^a-z0-9.]`)
)

// Slugify leaves ASCII letters, digits and dashes only, at most max of them; fallback where nothing is left.
func Slugify(text string, lower bool, max int, fallback string) string {
	text = strings.Map(func(r rune) rune {
		if r > 0x7f {
			return -1
		}
		return r
	}, norm.NFKD.String(umlauts.Replace(text)))
	if lower {
		text = strings.ToLower(text)
	}
	text = strings.Trim(others.ReplaceAllString(text, "-"), "-")
	if text = strings.Trim(text[:min(len(text), max)], "-"); text == "" {
		return fallback
	}
	return text
}

// Ext is os.path.splitext(name)[1]: the extension of the last part of a path.
func Ext(name string) string {
	_, ext := splitext(name[strings.LastIndexByte(name, '/')+1:])
	return ext
}

// splitext is os.path.splitext of a name without a folder: the dots a name starts with are no extension's.
func splitext(name string) (stem, ext string) {
	at := strings.LastIndexByte(name, '.')
	if at < 0 || strings.Trim(name[:at], ".") == "" {
		return name, ""
	}
	return name[:at], name[at:]
}

// SafeFilename is the stem and extension of an uploaded or attached file name, cleaned for the file system.
func SafeFilename(name string) (stem, ext string) {
	stem, ext = splitext(name[strings.LastIndexByte(name, '/')+1:])
	ext = notInExt.ReplaceAllString(pytext.Lower(ext), "")
	return Slugify(stem, false, 80, "datei"), ext[:min(len(ext), 10)]
}

// CompanySlug is the company's folder, and its part of a file's name.
func CompanySlug(company string) string { return Slugify(company, true, 40, "firma") }

func senderSlug(domain string) string { return Slugify(domain, true, 40, "unbekannt") }

// Writer is what an upload's bytes are written to, here and in the temporary file of a form (a variable for the tests,
// which let the disk fill up).
var Writer = func(file *os.File) io.Writer { return file }

// Store is the files of the folder Dir.
type Store struct{ Dir string }

// ForCompany saves r as <company>/<date>_<company>_<name>.<ext>.
func (s Store) ForCompany(company string, day stored.Date, name string, r io.Reader) (string, int64, error) {
	slug := CompanySlug(company)
	stem, ext := SafeFilename(name)
	return s.create(slug, datedName(day, slug, stem), ext, r)
}

// InInbox saves a file of an unassigned e-mail as _posteingang/<date>_<sender domain>_<name>.<ext>.
func (s Store) InInbox(domain string, day stored.Date, name string, r io.Reader) (string, int64, error) {
	stem, ext := SafeFilename(name)
	return s.create(inboxFolder, datedName(day, senderSlug(domain), stem), ext, r)
}

// Document saves a document as _unterlagen/<folder>/<date>_<folder>_<title>.<ext of the upload>.
func (s Store) Document(category string, day stored.Date, title, name string, r io.Reader) (string, int64, error) {
	folder, err := categoryFolder(category)
	if err != nil {
		return "", 0, err
	}
	_, ext := SafeFilename(name)
	// The title is slugified first, so dots in it can't be taken for the extension
	stem, ext := SafeFilename(Slugify(title, false, 80, "dokument") + ext)
	return s.create(documentsFolder+"/"+folder, datedName(day, folder, stem), ext, r)
}

func categoryFolder(category string) (string, error) {
	folder, ok := categoryFolders[category]
	if !ok {
		return "", fmt.Errorf("files: no category %q", category)
	}
	return folder, nil
}

func datedName(day stored.Date, prefix, stem string) string {
	return day.Format("2006-01-02") + "_" + prefix + "_" + stem
}

// reserve creates the first of <base><ext>, <base>_2<ext>, ... in the folder that isn't there yet, and makes the
// folder, too.
func (s Store) reserve(folder, base, ext string) (file *os.File, rel string, err error) {
	dir := filepath.Join(s.Dir, folder)
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return nil, "", err
	}
	name := base + ext
	for n := 2; ; n++ {
		file, err = os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if !errors.Is(err, fs.ErrExist) {
			return file, path.Join(folder, name), err
		}
		name = fmt.Sprintf("%s_%d%s", base, n, ext)
	}
}

// create writes a new file, which is on the disk when it returns; one that can't be written whole is removed.
func (s Store) create(folder, base, ext string, r io.Reader) (rel string, size int64, err error) {
	file, rel, err := s.reserve(folder, base, ext)
	if err != nil {
		return "", 0, err
	}
	size, err = io.Copy(Writer(file), r)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return "", 0, errors.Join(err, os.Remove(file.Name()))
	}
	return rel, size, nil
}

// Absolute is where the stored path is, as Path.resolve() has it (links followed); an error if that is outside.
func (s Store) Absolute(rel string) (string, error) {
	dir, err := filepath.Abs(s.Dir)
	if err != nil {
		return "", err
	}
	root, err := resolve("/", dir, 0)
	if err != nil {
		return "", err
	}
	found, err := resolve(root, rel, 0)
	if err != nil {
		return "", err
	}
	if found != root && !strings.HasPrefix(found, root+"/") {
		return "", errors.New("files: path outside the files folder")
	}
	return found, nil
}

// resolve walks name from the resolved folder base (from / for an absolute name) one part at a time, so a ".." counts
// from where a link led. What isn't there stays as it is named.
func resolve(base, name string, links int) (string, error) {
	if strings.HasPrefix(name, "/") {
		base = "/"
	}
	for _, part := range strings.Split(name, "/") {
		switch part {
		case "", ".":
		case "..":
			base = filepath.Dir(base)
		default:
			next := filepath.Join(base, part)
			target, err := os.Readlink(next)
			if err != nil {
				base = next
				continue
			}
			if links >= 40 {
				return "", errors.New("files: too many links in a path")
			}
			if base, err = resolve(base, target, links+1); err != nil {
				return "", err
			}
		}
	}
	return base, nil
}

// move moves a stored file to <folder>/<date>_<prefix>_<rest>; a missing file keeps its old path.
func (s Store) move(rel, folder, prefix string) (string, error) {
	source, err := s.Absolute(rel)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(source); errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return rel, nil
	} else if err != nil {
		return "", err
	}
	day, rest := time.Now().Format("2006-01-02"), filepath.Base(source)
	if parts := strings.SplitN(rest, "_", 3); len(parts) == 3 {
		day, rest = parts[0], parts[2]
	}
	stem, ext := splitext(rest)
	// The name is taken by an empty file, which the move then replaces
	file, target, err := s.reserve(folder, day+"_"+prefix+"_"+stem, ext)
	if err != nil {
		return "", err
	}
	if err = file.Close(); err == nil {
		err = os.Rename(source, file.Name())
	}
	if err != nil {
		return "", errors.Join(err, os.Remove(file.Name()))
	}
	return target, nil
}

// MoveToCompany moves a stored file into the company's folder, renamed with the company, and gives the new path.
func (s Store) MoveToCompany(rel, company string) (string, error) {
	slug := CompanySlug(company)
	return s.move(rel, slug, slug)
}

// MoveToInbox moves a stored file back to the inbox folder, renamed with the sender's domain.
func (s Store) MoveToInbox(rel, domain string) (string, error) {
	return s.move(rel, inboxFolder, senderSlug(domain))
}

// MoveDocument moves a document's file into the folder of its new category.
func (s Store) MoveDocument(rel, category string) (string, error) {
	folder, err := categoryFolder(category)
	if err != nil {
		return "", err
	}
	return s.move(rel, documentsFolder+"/"+folder, folder)
}

// Rename gives the file the other name, to undo a move. One that is there already is never overwritten: the error is
// then fs.ErrExist.
func (s Store) Rename(from, to string) error {
	source, err := s.Absolute(from)
	if err != nil {
		return err
	}
	target, err := s.Absolute(to)
	if err != nil {
		return err
	}
	// The name is taken by an empty file first, which the move then replaces
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	if err = file.Close(); err == nil {
		err = os.Rename(source, target)
	}
	if err != nil {
		return errors.Join(err, os.Remove(target))
	}
	return nil
}

// PutBack moves the file from back to its old name to, or, where that is taken by now, to the next free one; it gives
// the name the file then has, which is from where it couldn't be moved.
func (s Store) PutBack(from, to string) (string, error) {
	err := s.Rename(from, to)
	if err == nil {
		return to, nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return from, err
	}
	stem, ext := splitext(path.Base(to))
	source, err := s.Absolute(from)
	if err != nil {
		return from, err
	}
	file, free, err := s.reserve(path.Dir(to), stem, ext)
	if err != nil {
		return from, err
	}
	if err = file.Close(); err == nil {
		err = os.Rename(source, file.Name())
	}
	if err != nil {
		return from, errors.Join(err, os.Remove(file.Name()))
	}
	return free, nil
}

// Delete removes a stored file; one already gone is no error.
func (s Store) Delete(rel string) error {
	found, err := s.Absolute(rel)
	if err != nil {
		return err
	}
	// Not os.Remove, which would remove an empty folder, too
	if err := syscall.Unlink(found); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return &fs.PathError{Op: "unlink", Path: found, Err: err}
	}
	return nil
}
