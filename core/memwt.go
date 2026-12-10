package core

import (
	"fmt"
	"os"
)

// MemWorktree is an in-memory Worktree for tests and simulation.
type MemWorktree struct {
	Files map[string][]byte
	// FailAfter, when positive, makes Apply stop with an error after that
	// many file operations, simulating a crash in the middle.
	FailAfter int
	seen      map[string]Hash
	mtime     map[string]int64
	tick      int64
}

func NewMemWorktree() *MemWorktree {
	return &MemWorktree{Files: map[string][]byte{}, seen: map[string]Hash{}, mtime: map[string]int64{}}
}

// List reports a synthetic mtime that advances whenever a file's content
// changed since the previous List.
func (w *MemWorktree) List() (map[string]Stat, error) {
	out := make(map[string]Stat, len(w.Files))
	for p, b := range w.Files {
		if h := HashOf(b); w.seen[p] != h {
			w.tick++
			w.seen[p], w.mtime[p] = h, w.tick
		}
		out[p] = Stat{Size: int64(len(b)), MTime: w.mtime[p]}
	}
	return out, nil
}

func (w *MemWorktree) ReadFile(p string) ([]byte, error) {
	b, ok := w.Files[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), b...), nil
}

func (w *MemWorktree) Apply(write map[string][]byte, remove []string) error {
	ops := 0
	step := func() error {
		ops++
		if w.FailAfter > 0 && ops > w.FailAfter {
			return fmt.Errorf("memwt: simulated crash")
		}
		return nil
	}
	for p, b := range write {
		if err := step(); err != nil {
			return err
		}
		w.Files[p] = append([]byte(nil), b...)
	}
	for _, p := range remove {
		if err := step(); err != nil {
			return err
		}
		delete(w.Files, p)
	}
	return nil
}
