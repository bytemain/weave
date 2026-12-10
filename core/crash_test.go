package core

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/bytemain/weave/store"
)

// A crash in the middle of applying a merge must not leave the device in a
// state it cannot leave: after a restart it finishes the apply and converges.
func TestCrashDuringApplyRecovers(t *testing.T) {
	for failAfter := 1; failAfter <= 5; failAfter++ { // the apply is 5 writes and 1 removal
		c := newCluster(t, 2)
		for i := 0; i < 6; i++ {
			c.wts[0].Files[fmt.Sprintf("f%d.txt", i)] = []byte("v1")
		}
		c.settle()
		for i := 0; i < 6; i++ {
			c.wts[0].Files[fmt.Sprintf("f%d.txt", i)] = []byte("v2")
		}
		delete(c.wts[0].Files, "f5.txt")
		c.sync(0)

		c.wts[1].FailAfter = failAfter
		if _, err := c.devs[1].Sync(); err == nil {
			t.Fatalf("failAfter=%d: expected the simulated crash", failAfter)
		}
		c.wts[1].FailAfter = 0
		// Restart: a new Device over the same local store and worktree.
		d, err := NewDevice("dev1", c.devs[1].Local.S, c.remote, c.wts[1])
		if err != nil {
			t.Fatal(err)
		}
		d.Now = c.devs[1].Now
		c.devs[1] = d
		c.settle()
		c.assertConverged()
		if got := string(c.wts[1].Files["f0.txt"]); got != "v2" || len(c.wts[1].Files) != 5 {
			t.Fatalf("failAfter=%d: after recovery files=%v", failAfter, c.wts[1].Files)
		}
	}
}

// An edit the user makes during a crashed apply is kept, not overwritten.
func TestRecoveryKeepsUserEdit(t *testing.T) {
	c := newCluster(t, 2)
	c.wts[0].Files["a.txt"] = []byte("v1")
	c.wts[0].Files["b.txt"] = []byte("v1")
	c.settle()
	c.wts[0].Files["a.txt"] = []byte("v2")
	c.wts[0].Files["b.txt"] = []byte("v2")
	c.sync(0)
	c.wts[1].FailAfter = 1
	if _, err := c.devs[1].Sync(); err == nil {
		t.Fatal("expected the simulated crash")
	}
	c.wts[1].FailAfter = 0
	// Whichever file was not yet applied, the user now edits it.
	edited := "a.txt"
	if string(c.wts[1].Files["a.txt"]) == "v2" {
		edited = "b.txt"
	}
	c.wts[1].Files[edited] = []byte("mine")
	d, err := NewDevice("dev1", c.devs[1].Local.S, c.remote, c.wts[1])
	if err != nil {
		t.Fatal(err)
	}
	d.Now = c.devs[1].Now
	c.devs[1] = d
	c.settle()
	c.assertConverged()
	if got := string(c.wts[0].Files[edited]); got != "mine" {
		t.Fatalf("user edit lost: %s=%q", edited, got)
	}
}

func TestDirWorktreeSync(t *testing.T) {
	remote := store.NewDir(t.TempDir())
	var devs []*Device
	var roots []string
	for i := 0; i < 2; i++ {
		root := t.TempDir()
		d, err := NewDevice(fmt.Sprintf("dev%d", i), store.NewDir(t.TempDir()), remote, &DirWorktree{Root: root})
		if err != nil {
			t.Fatal(err)
		}
		devs, roots = append(devs, d), append(roots, root)
	}
	write := func(i int, p, s string) {
		full := filepath.Join(roots[i], p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sync := func(i int) *Result {
		r, err := devs[i].Sync()
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	write(0, "notes/a.txt", "a")
	write(0, "notes/deep/b.txt", "b")
	sync(0)
	sync(1)
	write(1, "notes/c.txt", "c")
	os.Remove(filepath.Join(roots[1], "notes/deep/b.txt"))
	write(0, "notes/a.txt", "a2")
	sync(1)
	sync(0)
	sync(1)
	for i := range devs {
		got, err := (&DirWorktree{Root: roots[i]}).List()
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for p := range got {
			names = append(names, p)
		}
		if len(names) != 2 || got["notes/a.txt"].Size != 2 || got["notes/c.txt"].Size != 1 {
			t.Fatalf("dev%d files: %v", i, got)
		}
	}
	// dev0 received the deletion from dev1: the emptied directory goes too.
	if _, err := os.Stat(filepath.Join(roots[0], "notes/deep")); !os.IsNotExist(err) {
		t.Fatal("dev0: empty directory left behind")
	}
	if devs[0].Head() != devs[1].Head() {
		t.Fatal("heads differ")
	}
	if !reflect.DeepEqual(sync(0).Changed, 0) {
		t.Fatal("idle sync changed files")
	}
}
