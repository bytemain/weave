package symerge

import (
	"bytes"
	"fmt"
	"math/rand"
	"sort"
	"testing"
)

// mutate applies random block edits to a real document and reports which
// blocks it edited or added (those must survive any merge) and which it
// deleted.
func mutate(t testing.TB, rng *rand.Rand, data []byte, tag string) (out []byte, kept, deleted map[string]bool) {
	root, err := parse(data)
	if err != nil {
		t.Fatal(err)
	}
	kept, deleted = map[string]bool{}, map[string]bool{}
	// Collect (parent, index) of every block child.
	type slot struct {
		parent *value
		idx    int
	}
	collect := func() []slot {
		var slots []slot
		var walk func(n *value)
		walk = func(n *value) {
			ch := n.get("Children")
			if ch == nil {
				return
			}
			for i, c := range ch.vals {
				if c.kind == 'o' && blockID(c) != "" {
					slots = append(slots, slot{ch, i})
					walk(c)
				}
			}
		}
		walk(root)
		return slots
	}
	var mark func(n *value, set map[string]bool)
	mark = func(n *value, set map[string]bool) {
		if id := blockID(n); id != "" {
			set[id] = true
			delete(kept, id)
		}
		if ch := n.get("Children"); ch != nil {
			for _, c := range ch.vals {
				if c.kind == 'o' {
					mark(c, set)
				}
			}
		}
	}
	for n := 0; n < 1+rng.Intn(4); n++ {
		slots := collect()
		if len(slots) == 0 {
			break
		}
		s := slots[rng.Intn(len(slots))]
		node := s.parent.vals[s.idx]
		switch rng.Intn(4) {
		case 0: // edit an attribute
			props := node.get("Properties")
			raw, _ := marshalNoEscape(fmt.Sprintf("%s-%d", tag, n))
			key := "custom-" + tag
			if rng.Intn(3) == 0 {
				key = "custom-shared" // both sides may set this one: a real collision
			}
			edited := node.with("Properties", props.with(key, &value{kind: 'r', raw: raw}))
			*node = *edited
			kept[blockID(node)] = true
		case 1: // delete
			mark(node, deleted)
			s.parent.vals = append(s.parent.vals[:s.idx:s.idx], s.parent.vals[s.idx+1:]...)
		case 2: // insert a new paragraph before it
			id := fmt.Sprintf("20990101000000-%s%04d", tag, rng.Intn(10000))
			if kept[id] {
				continue
			}
			fresh, _ := parse([]byte(`{"ID":"` + id + `","Type":"NodeParagraph","Properties":{"id":"` + id + `"},"Children":[{"Type":"NodeText","Data":"` + tag + `"}]}`))
			s.parent.vals = append(s.parent.vals[:s.idx:s.idx], append([]*value{fresh}, s.parent.vals[s.idx:]...)...)
			kept[id] = true
		case 3: // move to the end of the document
			s.parent.vals = append(s.parent.vals[:s.idx:s.idx], s.parent.vals[s.idx+1:]...)
			ch := root.get("Children")
			ch.vals = append(ch.vals, node)
		}
	}
	for id := range deleted {
		delete(kept, id)
	}
	return render(root, data), kept, deleted
}

func ids(t testing.TB, data []byte) map[string]bool {
	d, err := extract(data)
	if err != nil {
		t.Fatalf("merged document is invalid: %v", err)
	}
	out := map[string]bool{}
	for id := range d.blocks {
		out[id] = true
	}
	return out
}

func TestRandomEditsOnRealDocuments(t *testing.T) {
	fx := fixtures(t)
	var names []string
	for p := range fx {
		names = append(names, p)
	}
	sort.Strings(names)
	merges, lossyCount := 0, 0
	for seed := int64(1); seed <= 120; seed++ {
		rng := rand.New(rand.NewSource(seed))
		base := fx[names[rng.Intn(len(names))]]
		a, keptA, delA := mutate(t, rng, base, "aa")
		b, keptB, delB := mutate(t, rng, base, "bb")

		// A change on one side only must come through byte for byte.
		if got, lossy, ok := Merge(base, a, base); !ok || lossy || !bytes.Equal(got, a) {
			t.Fatalf("seed %d: one-sided change (first) altered: ok=%v lossy=%v", seed, ok, lossy)
		}
		if got, lossy, ok := Merge(base, base, b); !ok || lossy || !bytes.Equal(got, b) {
			t.Fatalf("seed %d: one-sided change (second) altered: ok=%v lossy=%v", seed, ok, lossy)
		}

		got, lossy, ok := Merge(base, a, b)
		if !ok {
			t.Fatalf("seed %d: merge refused", seed)
		}
		merges++
		if lossy {
			lossyCount++
		}
		again, _, _ := Merge(base, a, b)
		if !bytes.Equal(got, again) {
			t.Fatalf("seed %d: merge is not deterministic", seed)
		}
		have := ids(t, got) // also proves: parses, no duplicate IDs
		for id := range keptA {
			if !have[id] {
				t.Fatalf("seed %d: block %s edited by first is gone", seed, id)
			}
		}
		for id := range keptB {
			if !have[id] {
				t.Fatalf("seed %d: block %s edited by second is gone", seed, id)
			}
		}
		// Nothing appears from nowhere, and a block deleted on both sides
		// stays deleted.
		all := ids(t, a)
		for id := range ids(t, b) {
			all[id] = true
		}
		for id := range have {
			if !all[id] {
				t.Fatalf("seed %d: block %s exists on neither side", seed, id)
			}
			if delA[id] && delB[id] {
				t.Fatalf("seed %d: block %s deleted on both sides came back", seed, id)
			}
		}
	}
	t.Logf("%d merges, %d lossy", merges, lossyCount)
}
