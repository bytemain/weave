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

func opsDir(docID string) string { return SidecarDir + "ops/" + docID + "/" }

// Mergers says how to merge file types, by extension (".sy"). Docs are
// tried first; Content is the three-way fallback.
type Mergers struct {
	Content map[string]ContentMerger
	Docs    map[string]DocMerger
}

type side struct {
	commit Hash
	time   int64
	files  Files
}

// before reports whether s wins ties against t. The rule depends only on the
// two commits, so both devices pick the same winner.
func (s side) wins(t side) bool {
	if s.time != t.time {
		return s.time > t.time
	}
	return s.commit > t.commit
}

// mergeFiles merges two file sets against their base. It never drops data
// silently: when both sides changed a file and no merger applies, the
// winning side's version is kept and the other is reported as a Loser. An
// edit always beats a deletion.
func (o Objects) mergeFiles(base Files, x, y side, mergers Mergers) (Files, []Loser, error) {
	first, second := x, y
	if y.wins(x) {
		first, second = y, x
	}
	paths := map[string]bool{}
	for p := range base {
		paths[p] = true
	}
	for p := range first.files {
		paths[p] = true
	}
	for p := range second.files {
		paths[p] = true
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)

	out := Files{}
	var losers []Loser
	type rescue struct {
		path            string
		editor, remover side
	}
	var rescued []rescue
	for _, p := range sorted {
		b, f, s := base[p], first.files[p], second.files[p]
		var res Hash
		switch {
		case f == s:
			res = f
		case f == b:
			res = s
		case s == b:
			res = f
		case f == "": // first deleted, second edited: the edit survives
			res = s
			rescued = append(rescued, rescue{p, second, first})
		case s == "":
			res = f
			rescued = append(rescued, rescue{p, first, second})
		default:
			merged, lossy, ok, err := o.mergeDoc(mergers.Docs[path.Ext(p)], first.files, second.files, f, s)
			if err != nil {
				return nil, nil, err
			}
			if !ok {
				merged, lossy, ok, err = o.mergeContent(mergers.Content[path.Ext(p)], b, f, s)
				if err != nil {
					return nil, nil, err
				}
			}
			if ok {
				res = merged
			} else {
				res = f
			}
			if !ok || lossy {
				losers = append(losers, Loser{Path: p, Hash: s, From: second.commit})
			}
		}
		if res != "" {
			out[p] = res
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
		edited, err := o.Get(r.editor.files[r.path])
		if err != nil {
			return nil, nil, err
		}
		id := m.DocID(edited)
		if id == "" {
			continue
		}
		var dest string
		for q, h := range r.remover.files {
			if _, inBase := base[q]; inBase || path.Ext(q) != path.Ext(r.path) || out[q] != h {
				continue
			}
			if _, has := r.editor.files[q]; has {
				continue
			}
			data, err := o.Get(h)
			if err != nil {
				return nil, nil, err
			}
			if m.DocID(data) == id && (dest == "" || q < dest) {
				dest = q
			}
		}
		if dest == "" {
			continue
		}
		fFiles, sFiles, fh, sh := r.remover.files, r.editor.files, r.remover.files[dest], r.editor.files[r.path]
		if r.editor.commit == first.commit {
			fFiles, sFiles, fh, sh = sFiles, fFiles, sh, fh
		}
		merged, lossy, ok, err := o.mergeDoc(m, fFiles, sFiles, fh, sh)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			merged, lossy, ok, err = o.mergeContent(mergers.Content[path.Ext(r.path)], base[r.path], fh, sh)
			if err != nil {
				return nil, nil, err
			}
		}
		if !ok {
			continue // cannot merge: keep both files rather than drop the edit
		}
		out[dest] = merged
		delete(out, r.path)
		if lossy {
			losers = append(losers, Loser{Path: dest, Hash: sh, From: second.commit})
		}
	}
	return out, losers, nil
}

// batches reads a document's operation batches out of a file set.
func (o Objects) batches(files Files, docID string) (map[string][]byte, error) {
	dir := opsDir(docID)
	out := map[string][]byte{}
	for p, h := range files {
		if strings.HasPrefix(p, dir) {
			data, err := o.Get(h)
			if err != nil {
				return nil, err
			}
			out[p[len(dir):]] = data
		}
	}
	return out, nil
}

func (o Objects) mergeDoc(m DocMerger, first, second Files, f, s Hash) (Hash, bool, bool, error) {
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
	if id == "" || id != m.DocID(sd) {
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

// baseFiles returns the file set two commits should be merged against. With
// several merge bases (a criss-cross history) the bases are merged with each
// other first, recursively, as git's recursive strategy does.
func (o Objects) baseFiles(a, b Hash, mergers Mergers) (Files, error) {
	bases, err := o.MergeBases(a, b)
	if err != nil {
		return nil, err
	}
	if len(bases) == 0 {
		return Files{}, nil
	}
	cur, err := o.sideOf(bases[0])
	if err != nil {
		return nil, err
	}
	for _, next := range bases[1:] {
		ns, err := o.sideOf(next)
		if err != nil {
			return nil, err
		}
		inner, err := o.baseFiles(cur.commit, next, mergers)
		if err != nil {
			return nil, err
		}
		files, _, err := o.mergeFiles(inner, cur, ns, mergers)
		if err != nil {
			return nil, err
		}
		// The virtual base keeps the identity of the larger real base for
		// tie-breaking and further base lookups.
		if ns.wins(cur) {
			cur = ns
		}
		cur.files = files
	}
	return cur.files, nil
}

func (o Objects) sideOf(h Hash) (side, error) {
	c, err := o.GetCommit(h)
	if err != nil {
		return side{}, err
	}
	files, err := o.Files(c.Tree)
	return side{commit: h, time: c.Time, files: files}, err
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
	base, err := o.baseFiles(a, b, mergers)
	if err != nil {
		return "", err
	}
	files, losers, err := o.mergeFiles(base, x, y, mergers)
	if err != nil {
		return "", err
	}
	tree, err := o.PutFiles(files, nil)
	if err != nil {
		return "", err
	}
	ca, _ := o.GetCommit(a)
	cb, _ := o.GetCommit(b)
	m := &Commit{Tree: tree, Parents: []Hash{a, b}, Losers: losers}
	m.Gen = max(ca.Gen, cb.Gen) + 1
	m.Time = max(ca.Time, cb.Time)
	return o.PutCommit(m)
}
