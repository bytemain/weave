package core

// MemWorktree is an in-memory Worktree for tests and simulation.
type MemWorktree struct{ Files map[string][]byte }

func NewMemWorktree() *MemWorktree { return &MemWorktree{Files: map[string][]byte{}} }

func (w *MemWorktree) Read() (map[string][]byte, error) {
	out := make(map[string][]byte, len(w.Files))
	for p, b := range w.Files {
		out[p] = append([]byte(nil), b...)
	}
	return out, nil
}

func (w *MemWorktree) Apply(write map[string][]byte, remove []string) error {
	for p, b := range write {
		w.Files[p] = append([]byte(nil), b...)
	}
	for _, p := range remove {
		delete(w.Files, p)
	}
	return nil
}
