// Package store defines the dumb key-value storage a repository lives on.
// Every key is written at most once with one content (objects are named by
// their hash, head pointers by generation and hash), so the engine never
// needs overwrite, locking or conditional writes from the backend.
package store

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

var ErrNotFound = errors.New("store: not found")

type Store interface {
	Get(key string) ([]byte, error)
	// Put stores data under key. Writing the same key twice is allowed and
	// must be idempotent; callers only ever rewrite identical content.
	Put(key string, data []byte) error
	Has(key string) (bool, error)
	// List returns all keys with the given prefix, sorted.
	List(prefix string) ([]string, error)
	Delete(key string) error
}

// Mem is an in-memory Store, safe for concurrent use.
type Mem struct {
	mu sync.RWMutex
	m  map[string][]byte
	// Puts and Gets count operations, for cost assertions in tests.
	Puts, Gets int
}

func NewMem() *Mem { return &Mem{m: map[string][]byte{}} }

func (s *Mem) Get(key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Gets++
	d, ok := s.m[key]
	if !ok {
		return nil, ErrNotFound
	}
	return append([]byte(nil), d...), nil
}

func (s *Mem) Put(key string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Puts++
	s.m[key] = append([]byte(nil), data...)
	return nil
}

func (s *Mem) Has(key string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.m[key]
	return ok, nil
}

func (s *Mem) List(prefix string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var keys []string
	for k := range s.m {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, nil
}

func (s *Mem) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, key)
	return nil
}

// Dir stores each key as a file under a root directory. Writes go to a
// temporary file first and are renamed into place, so a crash never leaves a
// partially written object under its final name.
type Dir struct {
	Root string
	// Durable makes every Put wait for the disk. Leave it off for stores
	// of hash-named objects: a write lost in a power cut is detected on
	// read (the hash does not match) and fetched or produced again.
	Durable bool
}

func NewDir(root string) *Dir { return &Dir{Root: root} }

func (s *Dir) path(key string) string { return filepath.Join(s.Root, filepath.FromSlash(key)) }

func (s *Dir) Get(key string) ([]byte, error) {
	d, err := os.ReadFile(s.path(key))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return d, err
}

func (s *Dir) Put(key string, data []byte) error {
	p := s.path(key)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err = f.Write(data); err == nil && (s.Durable || !strings.HasPrefix(key, "o/")) {
		err = f.Sync() // pointers and local state are always written durably
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, p)
}

func (s *Dir) Has(key string) (bool, error) {
	_, err := os.Stat(s.path(key))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (s *Dir) List(prefix string) ([]string, error) {
	var keys []string
	err := filepath.WalkDir(s.Root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".tmp-") {
			return nil
		}
		rel, _ := filepath.Rel(s.Root, p)
		if k := filepath.ToSlash(rel); strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
		return nil
	})
	sort.Strings(keys)
	return keys, err
}

func (s *Dir) Delete(key string) error {
	err := os.Remove(s.path(key))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
