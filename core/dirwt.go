package core

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// DirWorktree is a directory on disk.
type DirWorktree struct {
	Root string
	// Ignore reports paths (slash-separated, relative) to leave alone.
	Ignore func(path string) bool

	mu      sync.Mutex
	written map[string]Stat
}

const tmpPrefix = ".weave-tmp-"

func (w *DirWorktree) List() (map[string]Stat, error) {
	out := map[string]Stat{}
	err := filepath.WalkDir(w.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(w.Root, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), tmpPrefix) || (w.Ignore != nil && w.Ignore(rel)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // directories are implied by files; links and devices are not synced
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil // removed while we walked
		} else if err != nil {
			return err
		}
		out[rel] = Stat{Size: info.Size(), MTime: info.ModTime().UnixNano()}
		return nil
	})
	return out, err
}

func (w *DirWorktree) abs(p string) string { return filepath.Join(w.Root, filepath.FromSlash(p)) }

func (w *DirWorktree) ReadFile(p string) ([]byte, error) { return os.ReadFile(w.abs(p)) }

// Apply writes every file to a temporary name and renames it into place, so
// a reader sees the old or the new content of a file, never a torn one.
// Files are written by several workers: flushing to disk is what takes the
// time, and it runs in parallel.
func (w *DirWorktree) Apply(write map[string][]byte, remove []string) error {
	w.mu.Lock()
	w.written = nil
	w.mu.Unlock()
	paths := make(chan string)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() {
			var first error
			for p := range paths {
				if err := w.writeFile(p, write[p]); err != nil && first == nil {
					first = err
				}
			}
			errs <- first
		}()
	}
	for p := range write {
		paths <- p
	}
	close(paths)
	var first error
	for i := 0; i < 8; i++ {
		if err := <-errs; err != nil && first == nil {
			first = err
		}
	}
	if first != nil {
		return first
	}
	for _, p := range remove {
		if err := os.Remove(w.abs(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		// Drop directories this left empty, up to the root.
		for dir := filepath.Dir(w.abs(p)); dir != filepath.Clean(w.Root); dir = filepath.Dir(dir) {
			if os.Remove(dir) != nil {
				break
			}
		}
	}
	return nil
}

func (w *DirWorktree) writeFile(p string, data []byte) error {
	dst := w.abs(p)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(dst), tmpPrefix+"*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	// The stat is taken from the file we wrote, before it gets its name:
	// whatever anyone does to the path afterwards shows as a difference.
	if info, serr := f.Stat(); err == nil && serr == nil {
		w.mu.Lock()
		if w.written == nil {
			w.written = map[string]Stat{}
		}
		w.written[p] = Stat{Size: info.Size(), MTime: info.ModTime().UnixNano()}
		w.mu.Unlock()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), dst)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// Written returns the stats of the files the last Apply wrote, as they were
// when written, and forgets them.
func (w *DirWorktree) Written() map[string]Stat {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.written
	w.written = nil
	return out
}
