package core

import (
	"path"
	"sort"
	"strings"
)

// ContentMerger merges two versions of one file that both changed since
// base (base is nil when the file did not exist there). first is the version
// that wins ties. It returns ok=false when it cannot merge, and lossy=true
// when it merged but had to drop part of second (the engine then records
// second's version as a Loser). It must give the same bytes on every device
// for the same three inputs.
type ContentMerger func(base, first, second []byte) (merged []byte, lossy, ok bool)

// DocMerger merges documents of one file type through operation sets
// instead of comparing three versions. The engine keeps each document's
// operation batches as files beside the data, under SidecarDir, where the
// ordinary tree merge unions them.
type DocMerger interface {
	// DocID is the document's stable identity ("" if it has none). It
	// survives renames and moves of the file.
	DocID(data []byte) string
	// Record describes how the document changed, given the batches so far.
	// An empty name means there is nothing to record.
	Record(device string, batches map[string][]byte, data []byte) (name string, batch []byte, ok bool)
	// Merge returns the document of the union of both batch sets. It must
	// refuse (ok=false) unless each set really describes its document.
	Merge(first, second map[string][]byte, firstDoc, secondDoc []byte) (merged []byte, lossy, ok bool)
}

// SidecarDir holds engine files that travel in commits but are never written
// to the worktree.
const SidecarDir = ".weave/"

// Batches of one document live in a shard directory, named
// "<docID>~<batch>": a few hundred directories in all, however many
// documents there are.
func opsShard(docID string) string { return SidecarDir + "ops/" + string(HashOf([]byte(docID))[:2]) }

func opsPath(docID, name string) string { return opsShard(docID) + "/" + docID + "~" + name }

func validDocID(id string) bool { return id != "" && !strings.ContainsAny(id, "/~") }

// Mergers says how to merge file types, by extension (".sy"). Docs are
// tried first; Content is the three-way fallback.
type Mergers struct {
	Content map[string]ContentMerger
	Docs    map[string]DocMerger
}

type side struct {
	commit Hash
	time   int64
	tree   Hash
}

// wins reports whether s wins ties against t. The rule depends only on the
// two commits, so both devices pick the same winner.
func (s side) wins(t side) bool {
	if s.time != t.time {
		return s.time > t.time
	}
	return s.commit > t.commit
}

// mergeTrees merges two trees against their base and returns the merged
// tree. It looks only at paths that differ from the base on either side. It
// never drops data silently: when both sides changed a file and no merger
// applies, the winning side's version is kept and the other is reported as
// a Loser. An edit always beats a deletion.
func (o Objects) mergeTrees(base Hash, x, y side, mergers Mergers) (Hash, []Loser, error) {
	first, second := x, y
	if y.wins(x) {
		first, second = y, x
	}
	df, err := o.Diff(base, first.tree)
	if err != nil {
		return "", nil, err
	}
	ds, err := o.Diff(base, second.tree)
	if err != nil {
		return "", nil, err
	}
	paths := make([]string, 0, len(df)+len(ds))
	for p := range df {
		paths = append(paths, p)
	}
	for p := range ds {
		if _, dup := df[p]; !dup {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	// versions of p: in the base, on first, on second.
	at := func(p string) (b, f, s Hash) {
		cf, inF := df[p]
		cs, inS := ds[p]
		switch {
		case inF && inS:
			return cf.From, cf.To, cs.To
		case inF:
			return cf.From, cf.To, cf.From
		default:
			return cs.From, cs.From, cs.To
		}
	}

	set := map[string]Hash{} // changes to apply on top of first's tree
	result := func(p string) Hash {
		if h, ok := set[p]; ok {
			return h
		}
		_, f, _ := at(p)
		return f
	}
	var losers []Loser
	type rescue struct {
		path                    string
		editor, remover         side
		editorDiff, removerDiff map[string]Change
	}
	var rescued []rescue
	for _, p := range paths {
		b, f, s := at(p)
		res := f
		switch {
		case f == s, s == b:
		case f == b:
			res = s
		case f == "": // first deleted, second edited: the edit survives
			res = s
			rescued = append(rescued, rescue{p, second, first, ds, df})
		case s == "":
			rescued = append(rescued, rescue{p, first, second, df, ds})
		default:
			merged, lossy, ok, err := o.mergeDoc(mergers.Docs[path.Ext(p)], first.tree, second.tree, f, s)
			if err != nil {
				return "", nil, err
			}
			if !ok {
				merged, lossy, ok, err = o.mergeContent(mergers.Content[path.Ext(p)], b, f, s)
				if err != nil {
					return "", nil, err
				}
			}
			if ok {
				res = merged
			}
			if !ok || lossy {
				losers = append(losers, Loser{Path: p, Hash: s, From: second.commit})
			}
		}
		if res != f {
			set[p] = res
		}
	}
	// A document that one side "deleted" while the other edited it may
	// really have been moved: the same document ID then shows up at a path
	// only the deleting side has. Follow the move and merge the edit in
	// there, instead of leaving the document at both paths.
	for _, r := range rescued {
		m := mergers.Docs[path.Ext(r.path)]
		if m == nil {
			continue
		}
		edited, err := o.Get(r.editorDiff[r.path].To)
		if err != nil {
			return "", nil, err
		}
		id := m.DocID(edited)
		if !validDocID(id) {
			continue
		}
		var dest string
		for q, c := range r.removerDiff {
			// q is new on the removing side, untouched by the editor, and
			// still that side's version in the result.
			if c.From != "" || c.To == "" || path.Ext(q) != path.Ext(r.path) || result(q) != c.To {
				continue
			}
			if _, touched := r.editorDiff[q]; touched {
				continue
			}
			data, err := o.Get(c.To)
			if err != nil {
				return "", nil, err
			}
			if m.DocID(data) == id && (dest == "" || q < dest) {
				dest = q
			}
		}
		if dest == "" {
			continue
		}
		// first's version, second's version of the one document.
		fh, sh := r.removerDiff[dest].To, r.editorDiff[r.path].To
		if r.editor.commit == first.commit {
			fh, sh = sh, fh
		}
		base := r.editorDiff[r.path].From
		merged, lossy, ok, err := o.mergeDoc(m, first.tree, second.tree, fh, sh)
		if err != nil {
			return "", nil, err
		}
		if !ok {
			merged, lossy, ok, err = o.mergeContent(mergers.Content[path.Ext(r.path)], base, fh, sh)
			if err != nil {
				return "", nil, err
			}
		}
		if !ok {
			continue // cannot merge: keep both files rather than drop the edit
		}
		set[dest] = merged
		set[r.path] = ""
		if lossy {
			losers = append(losers, Loser{Path: dest, Hash: sh, From: second.commit})
		}
	}
	tree, err := o.Patch(first.tree, set)
	return tree, losers, err
}

// batches reads a document's operation batches out of a tree.
func (o Objects) batches(tree Hash, docID string) (map[string][]byte, error) {
	out := map[string][]byte{}
	es, err := o.Lookup(tree, opsShard(docID))
	if err != nil {
		return nil, err
	}
	prefix := docID + "~"
	for name, e := range es {
		if !e.Dir && strings.HasPrefix(name, prefix) {
			data, err := o.Get(e.Hash)
			if err != nil {
				return nil, err
			}
			out[name[len(prefix):]] = data
		}
	}
	return out, nil
}

func (o Objects) mergeDoc(m DocMerger, first, second Hash, f, s Hash) (Hash, bool, bool, error) {
	if m == nil {
		return "", false, false, nil
	}
	fd, err := o.Get(f)
	if err != nil {
		return "", false, false, err
	}
	sd, err := o.Get(s)
	if err != nil {
		return "", false, false, err
	}
	id := m.DocID(fd)
	if !validDocID(id) || id != m.DocID(sd) {
		return "", false, false, nil
	}
	fb, err := o.batches(first, id)
	if err != nil {
		return "", false, false, err
	}
	sb, err := o.batches(second, id)
	if err != nil {
		return "", false, false, err
	}
	merged, lossy, ok := m.Merge(fb, sb, fd, sd)
	if !ok {
		return "", false, false, nil
	}
	h, err := o.PutBlob(merged)
	return h, lossy, true, err
}

func (o Objects) mergeContent(m ContentMerger, b, f, s Hash) (Hash, bool, bool, error) {
	if m == nil {
		return "", false, false, nil
	}
	var baseData []byte
	var err error
	if b != "" {
		if baseData, err = o.Get(b); err != nil {
			return "", false, false, err
		}
	}
	fd, err := o.Get(f)
	if err != nil {
		return "", false, false, err
	}
	sd, err := o.Get(s)
	if err != nil {
		return "", false, false, err
	}
	merged, lossy, ok := m(baseData, fd, sd)
	if !ok {
		return "", false, false, nil
	}
	h, err := o.PutBlob(merged)
	return h, lossy, true, err
}

// baseTree returns the tree two commits should be merged against ("" when
// they share no history). With several merge bases (a criss-cross history)
// the bases are merged with each other first, recursively, as git's
// recursive strategy does.
func (o Objects) baseTree(a, b Hash, mergers Mergers) (Hash, error) {
	bases, err := o.MergeBases(a, b)
	if err != nil {
		return "", err
	}
	if len(bases) == 0 {
		return "", nil
	}
	cur, err := o.sideOf(bases[0])
	if err != nil {
		return "", err
	}
	for _, next := range bases[1:] {
		ns, err := o.sideOf(next)
		if err != nil {
			return "", err
		}
		inner, err := o.baseTree(cur.commit, next, mergers)
		if err != nil {
			return "", err
		}
		tree, _, err := o.mergeTrees(inner, cur, ns, mergers)
		if err != nil {
			return "", err
		}
		// The virtual base keeps the identity of the larger real base for
		// tie-breaking and further base lookups.
		if ns.wins(cur) {
			cur = ns
		}
		cur.tree = tree
	}
	return cur.tree, nil
}

func (o Objects) sideOf(h Hash) (side, error) {
	c, err := o.GetCommit(h)
	if err != nil {
		return side{}, err
	}
	return side{commit: h, time: c.Time, tree: c.Tree}, nil
}

// Merge creates the merge commit of a and b and returns its hash. The commit
// carries no device and no wall-clock reading, so two devices that merge the
// same pair independently produce the very same object.
func (o Objects) Merge(a, b Hash, mergers Mergers) (Hash, error) {
	x, err := o.sideOf(a)
	if err != nil {
		return "", err
	}
	y, err := o.sideOf(b)
	if err != nil {
		return "", err
	}
	base, err := o.baseTree(a, b, mergers)
	if err != nil {
		return "", err
	}
	tree, losers, err := o.mergeTrees(base, x, y, mergers)
	if err != nil {
		return "", err
	}
	ca, err := o.GetCommit(a)
	if err != nil {
		return "", err
	}
	cb, err := o.GetCommit(b)
	if err != nil {
		return "", err
	}
	m := &Commit{Tree: tree, Parents: []Hash{a, b}, Losers: losers}
	m.Gen = max(ca.Gen, cb.Gen) + 1
	m.Time = max(ca.Time, cb.Time)
	return o.PutCommit(m)
}
