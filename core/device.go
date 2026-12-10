package core

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bytemain/weave/store"
)

// Worktree is the user's data directory as the engine sees it.
type Worktree interface {
	// Read returns every file's content by slash-separated path.
	Read() (map[string][]byte, error)
	// Apply writes and removes files. It must be all-or-nothing.
	Apply(write map[string][]byte, remove []string) error
}

// Device is one replica: a worktree, a local object cache and the shared
// remote store. A device only ever writes immutable objects and its own head
// pointers to the remote, so no two devices can overwrite each other.
type Device struct {
	ID      string
	Local   Objects
	Remote  store.Store
	WT      Worktree
	Mergers Mergers
	// Now returns wall-clock milliseconds; tests replace it.
	Now func() int64

	head Hash
}

const localHeadKey = "local/head"

func NewDevice(id string, local, remote store.Store, wt Worktree) (*Device, error) {
	if id == "" || strings.ContainsAny(id, "/ ") {
		return nil, fmt.Errorf("core: invalid device id %q", id)
	}
	d := &Device{ID: id, Local: Objects{local}, Remote: remote, WT: wt,
		Now: func() int64 { return time.Now().UnixMilli() }}
	if h, err := local.Get(localHeadKey); err == nil {
		d.head = Hash(h)
	} else if err != store.ErrNotFound {
		return nil, err
	}
	return d, nil
}

func (d *Device) Head() Hash { return d.head }

func (d *Device) setHead(h Hash) error {
	if err := d.Local.S.Put(localHeadKey, []byte(h)); err != nil {
		return err
	}
	d.head = h
	return nil
}

// Result says what one Sync did.
type Result struct {
	Head      Hash
	Committed bool    // local edits were recorded
	Merged    int     // foreign heads merged in
	Changed   int     // files written or removed in the worktree
	Losers    []Loser // versions set aside by merges in this sync
}

// Sync records local edits, merges every other device's head, applies the
// result to the worktree and publishes the new head.
func (d *Device) Sync() (*Result, error) {
	res := &Result{}

	// 1. Record local edits as a commit on top of our head.
	data, err := d.WT.Read()
	if err != nil {
		return nil, err
	}
	files := Files{}
	for p, b := range data {
		if files[p], err = d.Local.PutBlob(b); err != nil {
			return nil, err
		}
	}
	tree, err := d.Local.PutFiles(files, nil)
	if err != nil {
		return nil, err
	}
	var headCommit *Commit
	if d.head != "" {
		if headCommit, err = d.Local.GetCommit(d.head); err != nil {
			return nil, err
		}
	}
	if headCommit == nil || headCommit.Tree != tree {
		c := &Commit{Tree: tree, Device: d.ID, Gen: 1, Time: d.Now()}
		if headCommit != nil {
			c.Parents = []Hash{d.head}
			c.Gen = headCommit.Gen + 1
			c.Time = max(c.Time, headCommit.Time+1)
		}
		h, err := d.Local.PutCommit(c)
		if err != nil {
			return nil, err
		}
		if err := d.setHead(h); err != nil {
			return nil, err
		}
		res.Committed = true
	}
	localFiles := files

	// 2. Fetch every other device's latest head.
	heads, err := d.remoteHeads()
	if err != nil {
		return nil, err
	}
	candidates := map[Hash]bool{d.head: true}
	for dev, h := range heads {
		if dev == d.ID {
			continue
		}
		if err := d.fetch(h); err != nil {
			return nil, err
		}
		candidates[h] = true
	}

	// 3. Keep only the frontier (heads no other head descends from) and fold
	// it in hash order, so every device that sees the same heads computes
	// the same merge commits.
	var frontier []Hash
	for h := range candidates {
		dominated := false
		for other := range candidates {
			if other == h {
				continue
			}
			if ok, err := d.Local.IsAncestor(h, other); err != nil {
				return nil, err
			} else if ok {
				dominated = true
				break
			}
		}
		if !dominated {
			frontier = append(frontier, h)
		}
	}
	sort.Slice(frontier, func(i, j int) bool { return frontier[i] < frontier[j] })
	cur := frontier[0]
	for _, h := range frontier[1:] {
		if cur, err = d.Local.Merge(cur, h, d.Mergers); err != nil {
			return nil, err
		}
		mc, err := d.Local.GetCommit(cur)
		if err != nil {
			return nil, err
		}
		res.Losers = append(res.Losers, mc.Losers...)
		res.Merged++
	}

	// 4. Bring the worktree to the merged state, then move our head.
	if cur != d.head {
		cc, err := d.Local.GetCommit(cur)
		if err != nil {
			return nil, err
		}
		target, err := d.Local.Files(cc.Tree)
		if err != nil {
			return nil, err
		}
		write := map[string][]byte{}
		var remove []string
		for p, h := range target {
			if localFiles[p] != h {
				if write[p], err = d.Local.Get(h); err != nil {
					return nil, err
				}
			}
		}
		for p := range localFiles {
			if _, ok := target[p]; !ok {
				remove = append(remove, p)
			}
		}
		sort.Strings(remove)
		if len(write)+len(remove) > 0 {
			if err := d.WT.Apply(write, remove); err != nil {
				return nil, err
			}
		}
		res.Changed = len(write) + len(remove)
		if err := d.setHead(cur); err != nil {
			return nil, err
		}
	}

	// 5. Publish: objects first, the head pointer last, so a reader never
	// sees a head whose objects are missing.
	if heads[d.ID] != d.head {
		if err := d.push(d.head); err != nil {
			return nil, err
		}
	}
	res.Head = d.head
	return res, nil
}

func headPrefix(dev string) string { return "heads/" + dev + "/" }

// remoteHeads returns the latest published head of every device. A device's
// heads form a chain, so the largest generation is the latest.
func (d *Device) remoteHeads() (map[string]Hash, error) {
	keys, err := d.Remote.List("heads/")
	if err != nil {
		return nil, err
	}
	out := map[string]Hash{}
	for _, k := range keys { // sorted: later generations overwrite earlier
		parts := strings.Split(k, "/")
		if len(parts) != 3 {
			continue
		}
		i := strings.IndexByte(parts[2], '-')
		if i < 0 {
			continue
		}
		out[parts[1]] = Hash(parts[2][i+1:])
	}
	return out, nil
}

// fetch copies commit h and everything it needs from the remote. Objects are
// stored children first, so an object present locally means its whole
// subgraph is present and the walk can stop there.
func (d *Device) fetch(h Hash) error {
	return copyCommit(Objects{d.Remote}, d.Local, h)
}

// push is fetch in the other direction, followed by the head pointer.
func (d *Device) push(h Hash) error {
	if err := copyCommit(d.Local, Objects{d.Remote}, h); err != nil {
		return err
	}
	c, err := d.Local.GetCommit(h)
	if err != nil {
		return err
	}
	return d.Remote.Put(fmt.Sprintf("%s%016x-%s", headPrefix(d.ID), c.Gen, h), nil)
}

func copyCommit(from, to Objects, h Hash) error {
	// Iterative over the commit chain to keep long histories off the stack.
	var pending []Hash
	stack := []Hash{h}
	seen := map[Hash]bool{}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		if ok, err := to.Has(cur); err != nil {
			return err
		} else if ok {
			continue
		}
		c, err := from.GetCommit(cur)
		if err != nil {
			return err
		}
		pending = append(pending, cur)
		stack = append(stack, c.Parents...)
	}
	// Oldest first: a commit is written only after its parents and tree.
	for i := len(pending) - 1; i >= 0; i-- {
		c, err := from.GetCommit(pending[i])
		if err != nil {
			return err
		}
		if err := copyTree(from, to, c.Tree); err != nil {
			return err
		}
	}
	// Commits are written in generation order so parents always land first.
	type gc struct {
		h   Hash
		gen int64
	}
	var order []gc
	for _, p := range pending {
		c, _ := from.GetCommit(p)
		order = append(order, gc{p, c.Gen})
	}
	sort.Slice(order, func(i, j int) bool { return order[i].gen < order[j].gen })
	for _, e := range order {
		if err := copyObject(from, to, e.h); err != nil {
			return err
		}
	}
	return nil
}

func copyTree(from, to Objects, h Hash) error {
	if ok, err := to.Has(h); err != nil || ok {
		return err
	}
	t, err := from.GetTree(h)
	if err != nil {
		return err
	}
	for _, e := range t.Entries {
		if e.Dir {
			if err := copyTree(from, to, e.Hash); err != nil {
				return err
			}
		} else if err := copyObject(from, to, e.Hash); err != nil {
			return err
		}
	}
	return copyObject(from, to, h)
}

func copyObject(from, to Objects, h Hash) error {
	if ok, err := to.Has(h); err != nil || ok {
		return err
	}
	data, err := from.Get(h)
	if err != nil {
		return err
	}
	_, err = to.PutBlob(data)
	return err
}
