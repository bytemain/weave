package core

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"

	"github.com/bytemain/weave/store"
)

// Diff and Patch must agree with the flat view of trees, for random trees
// and random changes, and Patch must produce the same tree a full rebuild
// does (so equal content always means equal hash).
func TestDiffAndPatchMatchFlatView(t *testing.T) {
	for seed := int64(1); seed <= 200; seed++ {
		rng := rand.New(rand.NewSource(seed))
		o := Objects{store.NewMem()}
		randFiles := func() Files {
			f := Files{}
			for i := 0; i < rng.Intn(30); i++ {
				p := fmt.Sprintf("d%d/e%d/f%d", rng.Intn(3), rng.Intn(3), rng.Intn(4))
				switch rng.Intn(4) {
				case 0:
					p = fmt.Sprintf("f%d", rng.Intn(4))
				case 1:
					p = fmt.Sprintf("d%d/f%d", rng.Intn(3), rng.Intn(4))
				}
				f[p], _ = o.PutBlob([]byte(fmt.Sprint(rng.Intn(3))))
			}
			return f
		}
		a, b := randFiles(), randFiles()
		ta, _ := o.PutFiles(a, nil)
		tb, _ := o.PutFiles(b, nil)
		got, err := o.Diff(ta, tb)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]Change{}
		for p, h := range a {
			if b[p] != h {
				want[p] = Change{h, b[p]}
			}
		}
		for p, h := range b {
			if _, ok := a[p]; !ok {
				want[p] = Change{"", h}
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("seed %d: diff\n got %v\nwant %v", seed, got, want)
		}
		set := map[string]Hash{}
		for p, c := range got {
			set[p] = c.To
		}
		patched, err := o.Patch(ta, set)
		if err != nil {
			t.Fatal(err)
		}
		if patched != tb {
			pf, _ := o.Files(patched)
			t.Fatalf("seed %d: patch gave a different tree\n got %v\nwant %v", seed, pf, b)
		}
		for p, h := range b {
			if at, _ := o.FileAt(tb, p); at != h {
				t.Fatalf("seed %d: FileAt(%s) = %s", seed, p, at)
			}
		}
	}
}
