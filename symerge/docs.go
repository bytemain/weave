package symerge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Docs plugs the block CRDT into the sync engine (it implements
// core.DocMerger).
type Docs struct{}

func (Docs) DocID(data []byte) string {
	root, err := parse(data)
	if err != nil || root.kind != 'o' {
		return ""
	}
	return blockID(root)
}

// A document's first batch is the document itself, stored under a name
// ending in ".base": the engine already holds those bytes, so recording a
// document costs no extra storage. Its operations are derived on demand,
// the same on every device.
const baseSuffix = ".base"

func baseName(device string) string { return fmt.Sprintf("%016x-%s%s", 0, device, baseSuffix) }

func setOf(batches map[string][]byte) (*Set, bool) {
	s := NewSet()
	names := make([]string, 0, len(batches))
	for name := range batches {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		raw := batches[name]
		if strings.HasSuffix(name, baseSuffix) {
			if len(name) < 17+len(baseSuffix) {
				return nil, false
			}
			r := NewReplica(name[17 : len(name)-len(baseSuffix)])
			b, err := r.Ingest(raw)
			if err != nil {
				return nil, false
			}
			s.Add(b)
			continue
		}
		var b Batch
		if json.Unmarshal(raw, &b) != nil {
			return nil, false
		}
		s.Add(b)
	}
	return s, true
}

func (Docs) Record(device string, batches map[string][]byte, data []byte) (string, []byte, bool) {
	if len(batches) == 0 {
		if _, err := NewReplica(device).Ingest(data); err != nil {
			return "", nil, false
		}
		return baseName(device), data, true
	}
	set, ok := setOf(batches)
	if !ok {
		return "", nil, false
	}
	r := &Replica{Device: device, Set: set}
	b, err := r.Ingest(data)
	if err != nil {
		return "", nil, false
	}
	if len(b.Ops) == 0 {
		return "", nil, true
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return "", nil, false
	}
	return fmt.Sprintf("%016x-%s.json", b.Ops[len(b.Ops)-1].L, device), raw, true
}

func (Docs) Merge(first, second map[string][]byte, firstDoc, secondDoc []byte) ([]byte, bool, bool) {
	fs, ok1 := setOf(first)
	ss, ok2 := setOf(second)
	if !ok1 || !ok2 {
		return nil, false, false
	}
	// The operations must really describe the documents being merged;
	// otherwise something edited a file without recording it and the
	// three-way merge has to take over.
	if !bytes.Equal(fs.Materialize().Render(firstDoc), firstDoc) ||
		!bytes.Equal(ss.Materialize().Render(secondDoc), secondDoc) {
		return nil, false, false
	}
	union := NewSet()
	for _, set := range []*Set{fs, ss} {
		for _, o := range set.ops {
			union.ops[o.id] = o
		}
	}
	// Where concurrent edits collided inside a block, one side's change is
	// not in the result. Report collisions this merge introduced, so the
	// engine keeps that version findable.
	st := union.Materialize()
	known := map[string]bool{}
	for _, id := range fs.Materialize().Conflicts() {
		known[id] = true
	}
	for _, id := range ss.Materialize().Conflicts() {
		known[id] = true
	}
	lossy := false
	for _, id := range st.Conflicts() {
		if !known[id] {
			lossy = true
		}
	}
	return st.Render(firstDoc), lossy, true
}
