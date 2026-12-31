package logging

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"galben.org/daemon/internal/oserr"
	api "galben.org/node/walletapi"
)

// Errors with a text that is safe to show.
var errUnsafeFile = errors.New("expected a private regular log file")
var errRecordSize = errors.New("record exceeds the log size limit")

// FileReason returns a fixed description of a file error, without any path.
func FileReason(err error) string {
	switch {
	case oserr.NoSpace(err):
		return "no space left on device"
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	case errors.Is(err, os.ErrNotExist):
		return "directory not found"
	case errors.Is(err, errUnsafeFile):
		return errUnsafeFile.Error()
	case errors.Is(err, errRecordSize):
		return errRecordSize.Error()
	default:
		return "log file I/O error"
	}
}

// Stream serializes writes and detaches the writer before close. Report
// failures directly to stderr because slog ignores handler errors.
type fileOutput struct {
	stderr     io.Writer
	diagnostic *slog.Logger
	log        *rotatingFile
}

// Write sends every record to stderr first. A failure of the file disables it
// but does not affect stderr.
func (w *fileOutput) Write(p []byte) (int, error) {
	n, err := w.stderr.Write(p)
	if w.log != nil {
		if fileErr := w.log.write(p); fileErr != nil {
			w.diagnostic.Error("[daemon] Log file write failed", "reason", FileReason(fileErr))
			if !errors.Is(fileErr, errRecordSize) {
				w.close()
			}
		}
	}
	return n, err
}

// close closes the file once and reports any failure.
func (w *fileOutput) close() {
	if w.log != nil {
		if err := w.log.close(); err != nil {
			w.diagnostic.Error("[daemon] Log file close failed", "reason", FileReason(err))
		}
		w.log = nil
	}
}

// rotatingFile is the active log file with its limits.
type rotatingFile struct {
	path        string
	limit, size int64
	count       int
	file        *os.File
}

// openRotating opens the log and removes the archives above the limit.
func openRotating(path string, limit int64, count int) (*rotatingFile, error) {
	r := &rotatingFile{path: path, limit: limit, count: count}
	if err := r.open(); err != nil {
		return nil, err
	}
	if err := r.archives(false); err != nil {
		r.close()
		return nil, err
	}
	return r, nil
}

// open creates the file, or opens an existing private one to append to it.
func (r *rotatingFile) open() error {
	f, err := api.CreatePrivateFile(r.path)
	if errors.Is(err, os.ErrExist) {
		info, err := os.Lstat(r.path)
		if err != nil {
			return err
		}
		if !privateFile(r.path, info) {
			return errUnsafeFile
		}
		f, err = os.OpenFile(r.path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		// Check that the file is still the one that was examined.
		current, err := f.Stat()
		if err != nil || !os.SameFile(info, current) || !privateFile(r.path, current) {
			f.Close()
			return errUnsafeFile
		}
		r.size = current.Size()
	} else if err != nil {
		return err
	} else {
		r.size = 0
	}
	r.file = f
	return nil
}

// close closes the active file. It can be called again.
func (r *rotatingFile) close() error {
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}

// Only canonical positive suffixes in the reserved archive namespace
// belong to this log. Scan existing files so a lower count applies on restart.
func (r *rotatingFile) archives(rotate bool) error {
	dir, base := filepath.Split(r.path)
	if dir == "" {
		dir = "."
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	prefix := base + ".galbend."
	var indices []int
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), prefix)
		if !ok {
			continue
		}
		i, err := strconv.Atoi(suffix)
		if err != nil || i < 1 || strconv.Itoa(i) != suffix {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !privateFile(filepath.Join(dir, entry.Name()), info) {
			return errUnsafeFile
		}
		indices = append(indices, i)
	}
	slices.Sort(indices)
	// Go from the oldest archive to the newest one, so that no rename
	// overwrites another archive.
	archive := func(i int) string { return r.path + ".galbend." + strconv.Itoa(i) }
	for _, i := range slices.Backward(indices) {
		if i >= r.count || rotate && i == r.count-1 {
			if err := os.Remove(archive(i)); err != nil {
				return err
			}
		} else if rotate {
			if err := os.Rename(archive(i), archive(i+1)); err != nil {
				return err
			}
		}
	}
	if !rotate {
		return nil
	}
	if r.count == 1 {
		return os.Remove(r.path)
	}
	return os.Rename(r.path, archive(1))
}

// write appends one record and rotates first if it does not fit.
func (r *rotatingFile) write(p []byte) error {
	if int64(len(p)) > r.limit {
		return errRecordSize
	}
	if int64(len(p)) > r.limit-r.size {
		// Another process may have replaced the file.
		opened, err := r.file.Stat()
		if err != nil {
			return err
		}
		current, err := os.Lstat(r.path)
		if err != nil {
			return err
		}
		if !os.SameFile(opened, current) || !privateFile(r.path, current) {
			return errUnsafeFile
		}
		if err := r.close(); err != nil {
			return err
		}
		if err := r.archives(true); err != nil {
			return err
		}
		if err := r.open(); err != nil {
			return err
		}
	}
	n, err := r.file.Write(p)
	r.size += int64(n)
	if err == nil && n != len(p) {
		return io.ErrShortWrite
	}
	return err
}
