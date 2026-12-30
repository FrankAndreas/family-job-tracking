package export

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// tempPrefix starts the name of every temporary ZIP: the app's own, so left ones can be told apart.
const tempPrefix = "family-jobs-export-"

// TempFile is a new temporary file for an export, which has no name any more: closing it frees it, however the export
// ends.
func TempFile() (*os.File, error) {
	file, err := os.CreateTemp("", tempPrefix+"*.zip")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(file.Name()); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// Rewind is the size of what was written to file, which is then read from its start.
func Rewind(file *os.File) (int64, error) {
	size, err := file.Seek(0, io.SeekEnd)
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	return size, err
}

// RemoveLeft removes the temporary ZIPs that a kill left in the moment before they lost their name. For the start.
func RemoveLeft() {
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		slog.Warn("Left exports can't be looked for", "error", err)
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, tempPrefix) || !strings.HasSuffix(name, ".zip") {
			continue
		}
		if err := os.Remove(filepath.Join(os.TempDir(), name)); err != nil {
			slog.Warn("A temporary export is left", "error", err)
		}
	}
}
