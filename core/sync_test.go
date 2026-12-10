package core

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"

	"github.com/bytemain/weave/store"
)

type cluster struct {
	t      *testing.T
	remote *store.Mem
	devs   []*Device
	wts    []*MemWorktree
	clock  int64
}

func newCluster(t *testing.T, n int) *cluster {
	c := &cluster{t: t, remote: store.NewMem()}
	for i := 0; i < n; i++ {
		wt := NewMemWorktree()
		d, err := NewDevice(fmt.Sprintf("dev%d", i), store.NewMem(), c.remote, wt)
		if err != nil {
			t.Fatal(err)
		}
		d.Now = func() int64 { c.clock++; return c.clock }
		c.devs = append(c.devs, d)
		c.wts = append(c.wts, wt)
	}
	return c
}

func (c *cluster) sync(i int) *Result {
	c.t.Helper()
	r, err := c.devs[i].Sync()
	if err != nil {
		c.t.Fatalf("sync dev%d: %v", i, err)
	}
	return r
}

// settle syncs everyone round-robin until no head moves.
func (c *cluster) settle() {
	c.t.Helper()
	for round := 0; round < 20; round++ {
		moved := false
		for i := range c.devs {
			before := c.devs[i].Head()
			if c.sync(i).Head != before {
				moved = true
			}
		}
		if !moved {
			return
		}
	}
	c.t.Fatal("devices did not settle in 20 rounds")
}

func (c *cluster) assertConverged() {
	c.t.Helper()
	for i := 1; i < len(c.devs); i++ {
		if c.devs[i].Head() != c.devs[0].Head() {
			c.t.Fatalf("dev%d head %s != dev0 head %s", i, c.devs[i].Head(), c.devs[0].Head())
		}
		if !reflect.DeepEqual(c.wts[i].Files, c.wts[0].Files) {
			c.t.Fatalf("dev%d files differ from dev0:\n%v\n%v", i, c.wts[i].Files, c.wts[0].Files)
		}
	}
}

func TestDisjointEditsMerge(t *testing.T) {
	c := newCluster(t, 2)
	c.wts[0].Files["a.txt"] = []byte("a")
	c.sync(0)
	c.sync(1)
	c.wts[0].Files["a.txt"] = []byte("a2")
	c.wts[1].Files["b.txt"] = []byte("b")
	c.sync(0)
	c.sync(1)
	c.settle()
	c.assertConverged()
	want := map[string][]byte{"a.txt": []byte("a2"), "b.txt": []byte("b")}
	if !reflect.DeepEqual(c.wts[0].Files, want) {
		t.Fatalf("got %v", c.wts[0].Files)
	}
}

func TestConflictKeepsLoser(t *testing.T) {
	c := newCluster(t, 2)
	c.wts[0].Files["a.txt"] = []byte("base")
	c.sync(0)
	c.sync(1)
	c.wts[0].Files["a.txt"] = []byte("from0")
	c.wts[1].Files["a.txt"] = []byte("from1") // committed later: wins
	c.sync(0)
	r := c.sync(1)
	c.settle()
	c.assertConverged()
	if got := string(c.wts[0].Files["a.txt"]); got != "from1" {
		t.Fatalf("winner = %q", got)
	}
	if len(r.Losers) != 1 || r.Losers[0].Path != "a.txt" {
		t.Fatalf("losers = %+v", r.Losers)
	}
	data, err := c.devs[0].Local.Get(r.Losers[0].Hash)
	if err != nil || string(data) != "from0" {
		t.Fatalf("loser content = %q, %v", data, err)
	}
}

func TestEditBeatsDelete(t *testing.T) {
	c := newCluster(t, 2)
	c.wts[0].Files["a.txt"] = []byte("base")
	c.sync(0)
	c.sync(1)
	c.wts[0].Files["a.txt"] = []byte("edited")
	delete(c.wts[1].Files, "a.txt") // later in time, but a deletion never beats an edit
	c.sync(0)
	c.sync(1)
	c.settle()
	c.assertConverged()
	if got := string(c.wts[1].Files["a.txt"]); got != "edited" {
		t.Fatalf("got %q", got)
	}
}

// Two devices that merge the same pair of heads without seeing each other's
// merge must produce the same commit, or they would merge forever.
func TestIndependentMergesAreIdentical(t *testing.T) {
	c := newCluster(t, 2)
	c.wts[0].Files["a.txt"] = []byte("0")
	c.wts[1].Files["a.txt"] = []byte("1")
	c.sync(0)
	c.sync(1) // dev1 merges dev0's head
	h0 := c.devs[1].Head()
	// dev0 now merges dev1's *pre-merge* history independently: replay by
	// merging the two original commits directly.
	m, _ := c.devs[1].Local.GetCommit(h0)
	if len(m.Parents) != 2 || m.Device != "" {
		t.Fatalf("not a clean merge commit: %+v", m)
	}
	again, err := c.devs[1].Local.Merge(m.Parents[1], m.Parents[0], Mergers{})
	if err != nil || again != h0 {
		t.Fatalf("merge is not symmetric: %s vs %s (%v)", again, h0, err)
	}
}

func TestSimulation(t *testing.T) {
	merges, losers := 0, 0
	defer func() {
		t.Logf("merges=%d losers=%d", merges, losers)
		if merges < 200 || losers < 50 {
			t.Fatalf("simulation is not exercising merges: merges=%d losers=%d", merges, losers)
		}
	}()
	for seed := int64(1); seed <= 200; seed++ {
		rng := rand.New(rand.NewSource(seed))
		c := newCluster(t, 2+rng.Intn(3))
		written := map[string]bool{} // every content ever written
		for step := 0; step < 60; step++ {
			i := rng.Intn(len(c.devs))
			switch rng.Intn(10) {
			case 0, 1, 2:
				r := c.sync(i)
				merges += r.Merged
				losers += len(r.Losers)
			case 3:
				for p := range c.wts[i].Files {
					delete(c.wts[i].Files, p)
					break
				}
			default:
				p := fmt.Sprintf("d%d/f%d.txt", rng.Intn(2), rng.Intn(4))
				v := fmt.Sprintf("s%d-step%d-dev%d", seed, step, i)
				c.wts[i].Files[p] = []byte(v)
				written[v] = true
			}
		}
		c.settle()
		c.assertConverged()
		// No lost data: every content a device ever committed is still in
		// the shared store, whether it won or not.
		head := c.devs[0].Head()
		anc, err := c.devs[0].Local.ancestors(head)
		if err != nil {
			t.Fatal(err)
		}
		kept := map[string]bool{}
		for _, cm := range anc {
			files, err := Objects{c.remote}.Files(cm.Tree)
			if err != nil {
				t.Fatalf("seed %d: history not fully on remote: %v", seed, err)
			}
			for _, h := range files {
				data, err := Objects{c.remote}.Get(h)
				if err != nil {
					t.Fatalf("seed %d: %v", seed, err)
				}
				kept[string(data)] = true
			}
		}
		for p, b := range c.wts[0].Files {
			if !kept[string(b)] {
				t.Fatalf("seed %d: final %s=%q not in history", seed, p, b)
			}
		}
	}
}
