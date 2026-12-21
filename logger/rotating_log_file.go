package logger

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// rotatingLogFile owns only its active path and numbered .log siblings. A
// single API writer owns this family; normal deployment stops it before the
// next process starts. Unrelated and historical timestamped logs are untouched.
type rotatingLogFile struct {
	mu      sync.Mutex
	path    string
	limit   int64
	backups int
	file    *os.File
	size    int64
	closed  bool
}

func newRotatingLogFile(path string, limit int64, backups int) (*rotatingLogFile, error) {
	if limit <= 0 || backups < 1 {
		return nil, errors.New("invalid log retention limits")
	}
	w := &rotatingLogFile{path: path, limit: limit, backups: backups}
	for i := 1; i <= backups; i++ {
		if err := regularLogPath(w.archive(i)); err != nil {
			return nil, err
		}
	}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func regularLogPath(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("log path is not a regular file: %s", path)
	}
	return nil
}

func (w *rotatingLogFile) open() error {
	if err := regularLogPath(w.path); err != nil {
		return err
	}
	file, err := os.OpenFile(w.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}
	w.file, w.size = file, info.Size()
	return nil
}

// Higher numbers are newer so the existing dashboard's descending filename
// order remains chronological, with the active file first.
func (w *rotatingLogFile) archive(index int) string {
	ext := filepath.Ext(w.path)
	return fmt.Sprintf("%s.%d%s", strings.TrimSuffix(w.path, ext), index, ext)
}

func (w *rotatingLogFile) rotate() (err error) {
	active, err := os.Lstat(w.path)
	if err != nil {
		return err
	}
	opened, err := w.file.Stat()
	if err != nil {
		return err
	}
	if !active.Mode().IsRegular() || !os.SameFile(active, opened) {
		return errors.New("active log path was replaced")
	}
	for i := 1; i <= w.backups; i++ {
		if err := regularLogPath(w.archive(i)); err != nil {
			return err
		}
	}
	if err := w.file.Close(); err != nil {
		return err
	}
	w.file = nil
	defer func() {
		if openErr := w.open(); err == nil {
			err = openErr
		}
	}()
	if err = os.Remove(w.archive(1)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for i := 1; i < w.backups; i++ {
		if err = os.Rename(w.archive(i+1), w.archive(i)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.Rename(w.path, w.archive(w.backups))
}

func (w *rotatingLogFile) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if len(p) == 0 {
		return 0, nil
	}
	if int64(len(p)) > w.limit {
		return 0, errors.New("log write exceeds file size limit")
	}
	if w.file == nil {
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	// Rotate before a record, never in its middle (including UTF-8 messages).
	if w.size+int64(len(p)) > w.limit {
		if err := w.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	return n, err
}

func (w *rotatingLogFile) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	return w.file.Close()
}
