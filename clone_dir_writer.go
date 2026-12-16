package nanogit

import (
	"fmt"
	"os"
	"path/filepath"
)

// dirWriter writes files under root and keeps the last directory open, so
// consecutive files in one directory cost one open each instead of a walk
// from root. It is not safe for concurrent use.
type dirWriter struct {
	root *os.Root
	dir  string
	open *os.Root
}

func (w *dirWriter) write(path string, data []byte) error {
	dir, name := filepath.Split(filepath.FromSlash(path))
	if dir == "" {
		if err := w.root.WriteFile(name, data, 0644); err != nil {
			return fmt.Errorf("write file %s: %w", path, err)
		}
		return nil
	}
	if dir != w.dir {
		w.close()
		if err := w.root.MkdirAll(filepath.Clean(dir), 0755); err != nil {
			return fmt.Errorf("create parent directory for %s: %w", path, err)
		}
		open, err := w.root.OpenRoot(filepath.Clean(dir))
		if err != nil {
			return fmt.Errorf("open parent directory for %s: %w", path, err)
		}
		w.dir, w.open = dir, open
	}
	if err := w.open.WriteFile(name, data, 0644); err != nil {
		return fmt.Errorf("write file %s: %w", path, err)
	}
	return nil
}

func (w *dirWriter) close() {
	if w.open != nil {
		_ = w.open.Close()
		w.dir, w.open = "", nil
	}
}
