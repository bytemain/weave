package core

import (
	"path"
	"sort"
)

// ContentMerger merges two versions of one file that both changed since
// base (base is nil when the file did not exist there). first is the version
// that wins ties. It returns ok=false when it cannot merge, and lossy=true
// when it merged but had to drop part of second (the engine then records
// second's version as a Loser). It must give the same bytes on every device
// for the same three inputs.
type ContentMerger func(base, first, second []byte) (merged []byte, lossy, ok bool)

// Mergers maps a file extension (".sy") to its merger.
type Mergers map[string]ContentMerger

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
		case s == "":
			res = f
		default:
			merged, lossy, ok, err := o.mergeContent(mergers[path.Ext(p)], b, f, s)
			if err != nil {
				return nil, nil, err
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
	return out, losers, nil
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
