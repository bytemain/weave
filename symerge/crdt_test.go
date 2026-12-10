package symerge

import (
	"bytes"
	"math/rand"
	"sort"
	"testing"
)

func ingest(t *testing.T, r *Replica, doc []byte) Batch {
	t.Helper()
	b, err := r.Ingest(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A real document turned into operations and back is the same bytes, and
// looking at it again produces no operations.
func TestCRDTRoundTripRealDocuments(t *testing.T) {
	ops := 0
	for p, data := range fixtures(t) {
		r := NewReplica("a")
		b := ingest(t, r, data)
		ops += len(b.Ops)
		if got := r.Set.Materialize().Render(data); !bytes.Equal(got, data) {
			t.Fatalf("%s: round trip changed the document (%d -> %d bytes)", p, len(data), len(got))
		}
		if again := ingest(t, r, data); len(again.Ops) != 0 {
			t.Fatalf("%s: unchanged document produced %d ops", p, len(again.Ops))
		}
	}
	t.Logf("%d ops for the fixtures", ops)
}

// crdtMerge plays the three-way scenario through two replicas.
func crdtMerge(t *testing.T, base, a, b []byte) []byte {
	t.Helper()
	ra, rb := NewReplica("a"), NewReplica("b")
	rb.Set.Add(ingest(t, ra, base))
	ba := ingest(t, ra, a)
	bb := ingest(t, rb, b)
	ra.Set.Add(bb)
	rb.Set.Add(ba)
	x, y := ra.Set.Materialize().Render(base), rb.Set.Materialize().Render(base)
	if !bytes.Equal(x, y) {
		t.Fatalf("replicas differ:\n%s\n%s", x, y)
	}
	// Seeing the merged document must not make either replica produce ops.
	if extra := ingest(t, ra, x); len(extra.Ops) != 0 {
		t.Fatalf("merged document produced %d spurious ops: %+v", len(extra.Ops), extra.Ops)
	}
	return x
}

func checkCRDT(t *testing.T, base, a, b, want []byte) {
	t.Helper()
	if got := crdtMerge(t, base, a, b); string(got) != string(want) {
		t.Fatalf("merged:\n%s\nwant:\n%s", got, want)
	}
}

func TestCRDTIntentions(t *testing.T) {
	base := mk("a:one", "b:two", "c:three")
	// Edits to different blocks.
	checkCRDT(t, base, mk("a:ONE", "b:two", "c:three"), mk("a:one", "b:two", "c:THREE"), mk("a:ONE", "b:two", "c:THREE"))
	// Inserts at both ends.
	checkCRDT(t, base, mk("x:new", "a:one", "b:two", "c:three"), mk("a:one", "b:two", "c:three", "y:new"),
		mk("x:new", "a:one", "b:two", "c:three", "y:new"))
	// Delete unseen-edited block: gone. Delete versus concurrent edit: kept.
	checkCRDT(t, base, mk("a:one", "c:three"), mk("a:one", "b:two", "c:THREE"), mk("a:one", "c:THREE"))
	checkCRDT(t, base, mk("a:one", "c:three"), mk("a:one", "b:TWO", "c:three"), mk("a:one", "b:TWO", "c:three"))
	// Reorder on one side, edit on the other.
	checkCRDT(t, base, mk("c:three", "a:one", "b:two"), mk("a:one", "b:TWO", "c:three"), mk("c:three", "a:one", "b:TWO"))
	// Move into a list on one side, edit on the other.
	base = mk("a:one", "l", "  i:item", "b:two")
	checkCRDT(t, base, mk("a:one", "l", "  i:item", "  b:two"), mk("a:one", "l", "  i:item", "b:TWO"),
		mk("a:one", "l", "  i:item", "  b:TWO"))
	// A deleted container survives, with only what the other side added.
	base = mk("l", "  i:item", "z:end")
	checkCRDT(t, base, mk("z:end"), mk("l", "  i:item", "  j:more", "z:end"), mk("l", "  j:more", "z:end"))
}

func TestCRDTConcurrentMovesCannotLoop(t *testing.T) {
	base := mk("p", "  x:px", "q", "  y:qy")
	got := crdtMerge(t, base, mk("q", "  y:qy", "  p", "    x:px"), mk("p", "  x:px", "  q", "    y:qy"))
	d, err := extract(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p", "q", "x", "y"} {
		if d.blocks[id] == nil {
			t.Fatalf("block %s lost in %s", id, got)
		}
	}
}

func TestCRDTUndoDelete(t *testing.T) {
	r := NewReplica("a")
	ingest(t, r, mk("a:one", "b:two"))
	ingest(t, r, mk("a:one"))
	ingest(t, r, mk("a:one", "b:two"))
	if got, want := r.Set.Materialize().Render(nil), mk("a:one", "b:two"); string(got) != string(want) {
		t.Fatalf("got %s", got)
	}
}

// Several replicas edit real documents and exchange operations in random
// order, with loss and duplication. Once everyone has everything, everyone
// must hold the same valid document.
func TestCRDTConvergesOnRealDocuments(t *testing.T) {
	fx := fixtures(t)
	var names []string
	for p := range fx {
		names = append(names, p)
	}
	sort.Strings(names)
	totalOps := 0
	for seed := int64(1); seed <= 60; seed++ {
		rng := rand.New(rand.NewSource(seed))
		base := fx[names[rng.Intn(len(names))]]
		n := 2 + rng.Intn(3)
		reps := make([]*Replica, n)
		var all []Batch
		reps[0] = NewReplica("r0")
		first := ingest(t, reps[0], base)
		all = append(all, first)
		for i := 1; i < n; i++ {
			reps[i] = NewReplica("r" + string(rune('0'+i)))
			reps[i].Set.Add(first)
		}
		for step := 0; step < 12; step++ {
			i := rng.Intn(n)
			if rng.Intn(2) == 0 { // receive a random earlier batch (maybe again)
				reps[i].Set.Add(all[rng.Intn(len(all))])
				continue
			}
			cur := reps[i].Set.Materialize().Render(base)
			next, _, _ := mutate(t, rng, cur, reps[i].Device)
			b, err := reps[i].Ingest(next)
			if err == ErrUnsupported {
				continue
			} else if err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
			// What a replica ingests is what it then holds.
			if got := reps[i].Set.Materialize().Render(base); !bytes.Equal(got, next) {
				t.Fatalf("seed %d step %d: replica does not hold the document it just ingested", seed, step)
			}
			all = append(all, b)
			totalOps += len(b.Ops)
		}
		rng.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
		var want []byte
		for i, r := range reps {
			for _, b := range all {
				r.Set.Add(b)
			}
			got := r.Set.Materialize().Render(base)
			if i == 0 {
				want = got
				if _, err := extract(got); err != nil {
					t.Fatalf("seed %d: converged document is invalid: %v", seed, err)
				}
			} else if !bytes.Equal(got, want) {
				t.Fatalf("seed %d: replica %d differs from replica 0", seed, i)
			}
		}
	}
	t.Logf("%d ops exchanged", totalOps)
}
