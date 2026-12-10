package core

import (
	"sort"
	"strings"
)

// Change is one path that differs between two trees. An empty hash means
// the file is absent on that side.
type Change struct{ From, To Hash }

// Diff lists the files that differ between two trees. It descends only into
// directories whose hashes differ, so its cost follows the size of the
// difference, not the size of the trees. An empty tree hash means "nothing".
func (o Objects) Diff(a, b Hash) (map[string]Change, error) {
	out := map[string]Change{}
	return out, o.diff(a, b, "", out)
}

func (o Objects) entries(h Hash) (map[string]Entry, error) {
	m := map[string]Entry{}
	if h == "" {
		return m, nil
	}
	t, err := o.GetTree(h)
	if err != nil {
		return nil, err
	}
	for _, e := range t.Entries {
		m[e.Name] = e
	}
	return m, nil
}

func (o Objects) diff(a, b Hash, prefix string, out map[string]Change) error {
	if a == b {
		return nil
	}
	ea, err := o.entries(a)
	if err != nil {
		return err
	}
	eb, err := o.entries(b)
	if err != nil {
		return err
	}
	names := map[string]bool{}
	for n := range ea {
		names[n] = true
	}
	for n := range eb {
		names[n] = true
	}
	for n := range names {
		x, inA := ea[n]
		y, inB := eb[n]
		if inA && inB && x.Dir == y.Dir && x.Hash == y.Hash {
			continue
		}
		// Each side contributes a file, a directory, or nothing.
		var da, db, fa, fb Hash
		if inA && x.Dir {
			da = x.Hash
		} else if inA {
			fa = x.Hash
		}
		if inB && y.Dir {
			db = y.Hash
		} else if inB {
			fb = y.Hash
		}
		if fa != fb {
			out[prefix+n] = Change{fa, fb}
		}
		if da != db {
			if err := o.diff(da, db, prefix+n+"/", out); err != nil {
				return err
			}
		}
	}
	return nil
}

// Patch returns the tree that results from setting the given paths in tree
// (an empty hash removes the file). Only the directories on the way to a
// changed path are rewritten.
func (o Objects) Patch(tree Hash, set map[string]Hash) (Hash, error) {
	if len(set) == 0 && tree != "" {
		return tree, nil
	}
	paths := make([]string, 0, len(set))
	for p := range set {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h, _, err := o.patch(tree, paths, set, "")
	if err != nil {
		return "", err
	}
	if h == "" { // everything removed: the empty tree
		return o.PutTree(&Tree{})
	}
	return h, nil
}

// patch applies the paths (all under prefix) to one directory. It returns
// an empty hash when the directory ends up empty.
func (o Objects) patch(tree Hash, paths []string, set map[string]Hash, prefix string) (Hash, int, error) {
	es, err := o.entries(tree)
	if err != nil {
		return "", 0, err
	}
	sub := map[string][]string{}
	for _, p := range paths {
		rest := p[len(prefix):]
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			sub[rest[:i]] = append(sub[rest[:i]], p)
			continue
		}
		if h := set[p]; h == "" {
			if e, ok := es[rest]; ok && !e.Dir {
				delete(es, rest)
			}
		} else {
			es[rest] = Entry{Name: rest, Hash: h}
		}
	}
	for name, ps := range sub {
		var child Hash
		if e, ok := es[name]; ok && e.Dir {
			child = e.Hash
		}
		h, _, err := o.patch(child, ps, set, prefix+name+"/")
		if err != nil {
			return "", 0, err
		}
		if h == "" {
			if e, ok := es[name]; ok && e.Dir {
				delete(es, name)
			}
		} else {
			es[name] = Entry{Name: name, Dir: true, Hash: h}
		}
	}
	if len(es) == 0 {
		return "", 0, nil
	}
	t := &Tree{}
	for _, e := range es {
		t.Entries = append(t.Entries, e)
	}
	h, err := o.PutTree(t)
	return h, len(es), err
}

// Lookup returns the entries of the directory at path ("" is the root), or
// nil when there is no such directory.
func (o Objects) Lookup(tree Hash, dir string) (map[string]Entry, error) {
	cur := tree
	for _, part := range strings.Split(strings.Trim(dir, "/"), "/") {
		if part == "" {
			continue
		}
		es, err := o.entries(cur)
		if err != nil {
			return nil, err
		}
		e, ok := es[part]
		if !ok || !e.Dir {
			return nil, nil
		}
		cur = e.Hash
	}
	return o.entries(cur)
}

// FileAt returns the hash of the file at path, or "" when absent.
func (o Objects) FileAt(tree Hash, p string) (Hash, error) {
	dir, name := "", p
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		dir, name = p[:i], p[i+1:]
	}
	es, err := o.Lookup(tree, dir)
	if err != nil || es == nil {
		return "", err
	}
	if e, ok := es[name]; ok && !e.Dir {
		return e.Hash, nil
	}
	return "", nil
}
