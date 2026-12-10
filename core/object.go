// Package core is the sync engine: immutable content-addressed objects, a
// commit graph, per-device heads and deterministic three-way merging.
package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/bytemain/weave/store"
)

// Hash is the hex SHA-256 of an object's bytes. The empty Hash means "absent".
type Hash string

func HashOf(data []byte) Hash {
	sum := sha256.Sum256(data)
	return Hash(hex.EncodeToString(sum[:]))
}

func objKey(h Hash) string { return "o/" + string(h[:2]) + "/" + string(h) }

// Entry is one name in a directory tree.
type Entry struct {
	Name string `json:"n"`
	Dir  bool   `json:"d,omitempty"`
	Hash Hash   `json:"h"`
	Size int64  `json:"s,omitempty"`
}

// Tree is a directory: entries sorted by name. Two directories with the same
// content have the same hash, so comparing trees only descends where they
// differ.
type Tree struct {
	Entries []Entry `json:"e"`
}

// Commit is a snapshot of the whole data tree plus the snapshots it was made
// from. Order between commits comes from Parents, never from clocks.
type Commit struct {
	Tree    Hash   `json:"tree"`
	Parents []Hash `json:"parents,omitempty"`
	// Gen is 1 + the largest parent Gen; it bounds graph walks.
	Gen int64 `json:"gen"`
	// Time is a hybrid logical clock: wall milliseconds, but never less than
	// any parent's Time + 1. It only breaks ties between concurrent edits.
	Time int64 `json:"time"`
	// Device is empty on merge commits, which must hash identically no
	// matter which device computed them.
	Device string `json:"device,omitempty"`
	// Losers lists versions a merge had to set aside, so a UI can offer them
	// back. They stay reachable through the parents either way.
	Losers []Loser `json:"losers,omitempty"`
}

type Loser struct {
	Path string `json:"path"`
	Hash Hash   `json:"hash"` // empty when the losing side was a deletion
	From Hash   `json:"from"` // the parent commit that held this version
}

// Objects reads and writes immutable objects in a Store.
type Objects struct{ S store.Store }

func (o Objects) PutBlob(data []byte) (Hash, error) {
	h := HashOf(data)
	if ok, err := o.S.Has(objKey(h)); err != nil || ok {
		return h, err
	}
	return h, o.S.Put(objKey(h), data)
}

func (o Objects) Get(h Hash) ([]byte, error) {
	if len(h) < 2 {
		return nil, fmt.Errorf("core: invalid hash %q", h)
	}
	data, err := o.S.Get(objKey(h))
	if err != nil {
		return nil, fmt.Errorf("core: object %s: %w", h, err)
	}
	if HashOf(data) != h {
		return nil, fmt.Errorf("core: object %s is corrupt", h)
	}
	return data, nil
}

func (o Objects) Has(h Hash) (bool, error) { return o.S.Has(objKey(h)) }

func (o Objects) putJSON(v any) (Hash, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return o.PutBlob(data)
}

func (o Objects) PutTree(t *Tree) (Hash, error) {
	sort.Slice(t.Entries, func(i, j int) bool { return t.Entries[i].Name < t.Entries[j].Name })
	return o.putJSON(t)
}

func (o Objects) GetTree(h Hash) (*Tree, error) {
	data, err := o.Get(h)
	if err != nil {
		return nil, err
	}
	t := &Tree{}
	return t, json.Unmarshal(data, t)
}

func (o Objects) PutCommit(c *Commit) (Hash, error) {
	sort.Slice(c.Parents, func(i, j int) bool { return c.Parents[i] < c.Parents[j] })
	sort.Slice(c.Losers, func(i, j int) bool {
		a, b := c.Losers[i], c.Losers[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Hash < b.Hash
	})
	return o.putJSON(c)
}

func (o Objects) GetCommit(h Hash) (*Commit, error) {
	data, err := o.Get(h)
	if err != nil {
		return nil, err
	}
	c := &Commit{}
	return c, json.Unmarshal(data, c)
}

// Files is a flat view of a tree: slash-separated path to blob hash.
type Files map[string]Hash

// PutFiles stores the directory trees for a flat file set and returns the
// root tree hash. The empty set has a well-defined (empty tree) hash.
func (o Objects) PutFiles(files Files, sizes map[string]int64) (Hash, error) {
	type node struct {
		files map[string]Hash
		dirs  map[string]*node
	}
	newNode := func() *node { return &node{files: map[string]Hash{}, dirs: map[string]*node{}} }
	root := newNode()
	for p, h := range files {
		parts := strings.Split(p, "/")
		n := root
		for _, d := range parts[:len(parts)-1] {
			if n.dirs[d] == nil {
				n.dirs[d] = newNode()
			}
			n = n.dirs[d]
		}
		n.files[parts[len(parts)-1]] = h
	}
	var write func(n *node, prefix string) (Hash, error)
	write = func(n *node, prefix string) (Hash, error) {
		t := &Tree{}
		for name, h := range n.files {
			t.Entries = append(t.Entries, Entry{Name: name, Hash: h, Size: sizes[prefix+name]})
		}
		for name, d := range n.dirs {
			h, err := write(d, prefix+name+"/")
			if err != nil {
				return "", err
			}
			t.Entries = append(t.Entries, Entry{Name: name, Dir: true, Hash: h})
		}
		return o.PutTree(t)
	}
	return write(root, "")
}

// Files flattens the tree at h.
func (o Objects) Files(h Hash) (Files, error) {
	out := Files{}
	var walk func(h Hash, prefix string) error
	walk = func(h Hash, prefix string) error {
		t, err := o.GetTree(h)
		if err != nil {
			return err
		}
		for _, e := range t.Entries {
			if e.Dir {
				if err := walk(e.Hash, prefix+e.Name+"/"); err != nil {
					return err
				}
			} else {
				out[prefix+e.Name] = e.Hash
			}
		}
		return nil
	}
	return out, walk(h, "")
}
