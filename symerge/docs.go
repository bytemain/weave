package symerge

import (
	"bytes"
	"encoding/json"
	"fmt"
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

func setOf(batches map[string][]byte) (*Set, bool) {
	s := NewSet()
	for _, raw := range batches {
		var b Batch
		if json.Unmarshal(raw, &b) != nil {
			return nil, false
		}
		s.Add(b)
	}
	return s, true
}

func (Docs) Record(device string, batches map[string][]byte, data []byte) (string, []byte, bool) {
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
	// Two writes to the same block that did not see each other: one of
	// them is not in the result. Report it so the engine keeps that version
	// findable.
	lossy := false
	puts := map[string][2][]*opRef{} // per block: puts only first has, puts only second has
	for _, o := range union.ops {
		if o.Kind != opPut {
			continue
		}
		inF, inS := fs.ops[o.id] != nil, ss.ops[o.id] != nil
		if inF == inS {
			continue
		}
		pair := puts[o.Block]
		if inF {
			pair[0] = append(pair[0], o)
		} else {
			pair[1] = append(pair[1], o)
		}
		puts[o.Block] = pair
	}
	for _, pair := range puts {
		for _, a := range pair[0] {
			for _, b := range pair[1] {
				if !a.saw(b) && !b.saw(a) && !samePut(&a.Op, &b.Op) {
					lossy = true
				}
			}
		}
	}
	return union.Materialize().Render(firstDoc), lossy, true
}
