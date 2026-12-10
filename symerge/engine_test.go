package symerge

import (
	"bytes"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"

	"github.com/bytemain/weave/core"
	"github.com/bytemain/weave/store"
)

// countingDocs records how often the operation path merged a document and
// how often it had to refuse (leaving it to the three-way merge).
type countingDocs struct {
	Docs
	merged, refused *int
}

func (c countingDocs) Merge(first, second map[string][]byte, fd, sd []byte) ([]byte, bool, bool) {
	out, lossy, ok := c.Docs.Merge(first, second, fd, sd)
	if ok {
		*c.merged++
	} else {
		*c.refused++
	}
	return out, lossy, ok
}

type fleet struct {
	merged, refused int
	t               *testing.T
	devs            []*core.Device
	wts             []*core.MemWorktree
	clock           int64
}

func newFleet(t *testing.T, n int) *fleet {
	f := &fleet{t: t}
	remote := store.NewMem()
	for i := 0; i < n; i++ {
		wt := core.NewMemWorktree()
		d, err := core.NewDevice(fmt.Sprintf("dev%d", i), store.NewMem(), remote, wt)
		if err != nil {
			t.Fatal(err)
		}
		d.Now = func() int64 { f.clock++; return f.clock }
		d.Mergers = core.Mergers{
			Docs:    map[string]core.DocMerger{".sy": countingDocs{merged: &f.merged, refused: &f.refused}},
			Content: map[string]core.ContentMerger{".sy": Merge},
		}
		f.devs, f.wts = append(f.devs, d), append(f.wts, wt)
	}
	return f
}

func (f *fleet) sync(i int) *core.Result {
	f.t.Helper()
	r, err := f.devs[i].Sync()
	if err != nil {
		f.t.Fatalf("sync dev%d: %v", i, err)
	}
	return r
}

func (f *fleet) settle() {
	f.t.Helper()
	for round := 0; round < 20; round++ {
		moved := false
		for i := range f.devs {
			before := f.devs[i].Head()
			if f.sync(i).Head != before {
				moved = true
			}
		}
		if !moved {
			return
		}
	}
	f.t.Fatal("devices did not settle")
}

// Devices edit real documents block by block, offline, and sync in random
// order. They must end with identical, valid documents, and no engine file
// may ever appear in a worktree.
func TestEngineSyncsDocumentsThroughOperations(t *testing.T) {
	fx := fixtures(t)
	var names []string
	for p := range fx {
		names = append(names, p)
	}
	sort.Strings(names)
	losers, edits, merged, refused := 0, 0, 0, 0
	for seed := int64(1); seed <= 25; seed++ {
		rng := rand.New(rand.NewSource(seed))
		f := newFleet(t, 2+rng.Intn(2))
		docs := []string{"nb/" + fmt.Sprint(seed) + "a.sy", "nb/sub/" + fmt.Sprint(seed) + "b.sy"}
		// Two different documents: one document ID living at two paths
		// (a hand-copied file) shares one operation set and falls back to
		// the three-way merge, which is not what this test measures.
		pick := rng.Perm(len(names))
		for k, p := range docs {
			f.wts[0].Files[p] = fx[names[pick[k]]]
		}
		f.settle()
		for step := 0; step < 14; step++ {
			i := rng.Intn(len(f.devs))
			if rng.Intn(3) == 0 {
				losers += len(f.sync(i).Losers)
				continue
			}
			p := docs[rng.Intn(len(docs))]
			next, _, _ := mutate(t, rng, f.wts[i].Files[p], fmt.Sprintf("d%ds%d", i, step))
			f.wts[i].Files[p] = next
			edits++
		}
		for i := range f.devs {
			losers += len(f.sync(i).Losers)
		}
		f.settle()
		for i := range f.devs {
			if f.devs[i].Head() != f.devs[0].Head() {
				t.Fatalf("seed %d: heads differ", seed)
			}
			for p, data := range f.wts[i].Files {
				if strings.HasPrefix(p, core.SidecarDir) {
					t.Fatalf("seed %d: engine file %s in the worktree", seed, p)
				}
				if !bytes.Equal(data, f.wts[0].Files[p]) {
					t.Fatalf("seed %d: %s differs between dev%d and dev0", seed, p, i)
				}
				if _, err := extract(data); err != nil {
					t.Fatalf("seed %d: %s is invalid: %v", seed, p, err)
				}
			}
			if len(f.wts[i].Files) != len(docs) {
				t.Fatalf("seed %d: dev%d has %d files", seed, i, len(f.wts[i].Files))
			}
		}
		merged += f.merged
		refused += f.refused
	}
	t.Logf("%d edits, %d versions set aside, %d merges through operations, %d left to three-way", edits, losers, merged, refused)
	if merged == 0 || refused > merged/10 {
		t.Fatalf("operation path is not carrying the merges: %d merged, %d refused", merged, refused)
	}
}

// Three devices each change a different block of one document, twice over,
// without ever being online together. Nothing is set aside.
func TestEngineNoLosersForDisjointBlockEdits(t *testing.T) {
	f := newFleet(t, 3)
	doc := func(a, b, c string) []byte { return mk("a:"+a, "b:"+b, "c:"+c) }
	f.wts[0].Files["d.sy"] = doc("1", "1", "1")
	f.settle()
	losers := 0
	for round := 2; round <= 3; round++ {
		for i, id := range []string{"a", "b", "c"} {
			cur := string(f.wts[i].Files["d.sy"])
			// Replace this device's own block text only.
			old := fmt.Sprintf(`"id":"%s"},"Children":[{"Type":"NodeText","Data":"%d"}]`, id, round-1)
			nw := fmt.Sprintf(`"id":"%s"},"Children":[{"Type":"NodeText","Data":"%d"}]`, id, round)
			if !strings.Contains(cur, old) {
				t.Fatalf("round %d dev%d: block %s not at %d in %s", round, i, id, round-1, cur)
			}
			f.wts[i].Files["d.sy"] = []byte(strings.Replace(cur, old, nw, 1))
		}
		for i := range f.devs {
			losers += len(f.sync(i).Losers)
		}
		f.settle()
	}
	if got, want := string(f.wts[2].Files["d.sy"]), string(doc("3", "3", "3")); got != want {
		t.Fatalf("got %s", got)
	}
	if losers != 0 {
		t.Fatalf("%d versions set aside", losers)
	}
}

// One device moves a document to another folder while another edits it. The
// edit follows the document to its new place; no copy stays behind.
func TestEngineMoveAndEditDocument(t *testing.T) {
	for _, moverFirst := range []bool{true, false} {
		f := newFleet(t, 2)
		f.wts[0].Files["box1/doc.sy"] = mk("a:one", "b:two")
		f.wts[0].Files["box1/other.sy"] = []byte(`{"ID":"zz","Properties":{"id":"zz"}}`)
		f.settle()
		mover, editor := 0, 1
		if !moverFirst {
			mover, editor = 1, 0
		}
		f.wts[mover].Files["box2/doc.sy"] = f.wts[mover].Files["box1/doc.sy"]
		delete(f.wts[mover].Files, "box1/doc.sy")
		f.wts[editor].Files["box1/doc.sy"] = mk("a:one", "b:TWO", "c:three")
		f.sync(0)
		f.sync(1)
		f.settle()
		for i := range f.devs {
			if _, stale := f.wts[i].Files["box1/doc.sy"]; stale {
				t.Fatalf("moverFirst=%v dev%d: document still at its old path: %v", moverFirst, i, keys(f.wts[i].Files))
			}
			if got, want := string(f.wts[i].Files["box2/doc.sy"]), string(mk("a:one", "b:TWO", "c:three")); got != want {
				t.Fatalf("moverFirst=%v dev%d: moved document is %s", moverFirst, i, got)
			}
			if len(f.wts[i].Files) != 2 {
				t.Fatalf("dev%d files: %v", i, keys(f.wts[i].Files))
			}
		}
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// The whole engine works unchanged over an encrypted remote, and the remote
// never holds a readable byte of the documents.
func TestEngineOverEncryptedRemote(t *testing.T) {
	raw := store.NewMem()
	var devs []*core.Device
	var wts []*core.MemWorktree
	for i := 0; i < 2; i++ {
		sealed, err := store.OpenSealed(raw, "s3cret")
		if err != nil {
			t.Fatal(err)
		}
		wt := core.NewMemWorktree()
		d, err := core.NewDevice(fmt.Sprintf("dev%d", i), store.NewMem(), sealed, wt)
		if err != nil {
			t.Fatal(err)
		}
		d.Mergers = core.Mergers{Docs: map[string]core.DocMerger{".sy": Docs{}}}
		devs, wts = append(devs, d), append(wts, wt)
	}
	sync := func(i int) {
		t.Helper()
		if _, err := devs[i].Sync(); err != nil {
			t.Fatal(err)
		}
	}
	wts[0].Files["d.sy"] = mk("a:TOPSECRETone", "b:two")
	sync(0)
	sync(1)
	wts[0].Files["d.sy"] = mk("a:TOPSECRETone!", "b:two")
	wts[1].Files["d.sy"] = mk("a:TOPSECRETone", "b:two?")
	sync(0)
	sync(1)
	sync(0)
	if got, want := string(wts[0].Files["d.sy"]), string(mk("a:TOPSECRETone!", "b:two?")); got != want || string(wts[1].Files["d.sy"]) != want {
		t.Fatalf("got %s / %s", got, wts[1].Files["d.sy"])
	}
	keys, _ := raw.List("")
	for _, k := range keys {
		v, _ := raw.Get(k)
		if bytes.Contains(v, []byte("TOPSECRET")) || bytes.Contains(v, []byte("NodeText")) {
			t.Fatalf("plaintext on the remote in %s", k)
		}
	}
	if len(keys) < 10 {
		t.Fatalf("remote holds only %d keys", len(keys))
	}
}
