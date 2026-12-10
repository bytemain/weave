package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/bytemain/weave/store"
)

// Stat is what a worktree can tell about a file without reading it. It is
// only a hint for skipping unchanged files; identity is always the content.
type Stat struct {
	Size  int64 `json:"s"`
	MTime int64 `json:"m"` // nanoseconds
}

// Worktree is the user's data directory as the engine sees it.
type Worktree interface {
	// List returns every file by slash-separated path.
	List() (map[string]Stat, error)
	ReadFile(path string) ([]byte, error)
	// Apply writes and removes files; each file changes atomically.
	Apply(write map[string][]byte, remove []string) error
}

// ErrWorktreeChanged means files were modified while a sync was running.
// Nothing was overwritten; syncing again picks the new edits up.
var ErrWorktreeChanged = errors.New("core: worktree changed during sync")

type indexEntry struct {
	Stat
	Hash Hash `json:"h"`
}

const (
	localIndexKey   = "local/index"
	localPendingKey = "local/pending"
	localTrackedKey = "local/tracked"
)

// scan hashes the worktree, reading only files whose stat changed since the
// last scan. It returns the visible files (no engine files).
func (d *Device) scan() (Files, map[string]Stat, error) {
	stats, err := d.WT.List()
	if err != nil {
		return nil, nil, err
	}
	old := map[string]indexEntry{}
	if data, err := d.Local.S.Get(localIndexKey); err == nil {
		json.Unmarshal(data, &old)
	}
	now := d.Now() * int64(time.Millisecond)
	files := Files{}
	index := map[string]indexEntry{}
	dirty := len(old) != len(stats)
	for p, st := range stats {
		if strings.HasPrefix(p, SidecarDir) {
			continue
		}
		e, ok := old[p]
		// A file modified within the clock's resolution of now could change
		// again without its stat changing: never trust the cache for it.
		if !ok || e.Stat != st || now-st.MTime < int64(2*time.Second) {
			data, err := d.WT.ReadFile(p)
			if err != nil {
				return nil, nil, err
			}
			h, err := d.Local.PutBlob(data)
			if err != nil {
				return nil, nil, err
			}
			if !ok || e.Stat != st || e.Hash != h {
				dirty = true
			}
			e = indexEntry{Stat: st, Hash: h}
		}
		files[p] = e.Hash
		index[p] = e
	}
	if !dirty {
		return files, stats, nil
	}
	data, err := json.Marshal(index)
	if err != nil {
		return nil, nil, err
	}
	return files, stats, d.Local.S.Put(localIndexKey, data)
}

// tracked is the flat list of the head's visible files, kept beside the
// head so that finding local edits is a comparison in memory.
type tracked struct {
	Head  Hash  `json:"head"`
	Files Files `json:"files"`
}

func (d *Device) loadTracked() (Files, error) {
	if d.head == "" {
		return Files{}, nil
	}
	if d.tracked != nil && d.tracked.Head == d.head {
		return d.tracked.Files, nil
	}
	var t tracked
	if data, err := d.Local.S.Get(localTrackedKey); err == nil && json.Unmarshal(data, &t) == nil && t.Head == d.head {
		d.tracked = &t
		return t.Files, nil
	}
	// Missing or stale (a crash between two writes): rebuild from the tree.
	c, err := d.Local.GetCommit(d.head)
	if err != nil {
		return nil, err
	}
	all, err := d.Local.Files(c.Tree)
	if err != nil {
		return nil, err
	}
	files := Files{}
	for p, h := range all {
		if !strings.HasPrefix(p, SidecarDir) {
			files[p] = h
		}
	}
	return files, d.saveTracked(files)
}

func (d *Device) saveTracked(files Files) error {
	d.tracked = &tracked{Head: d.head, Files: files}
	data, err := json.Marshal(d.tracked)
	if err != nil {
		return err
	}
	return d.Local.S.Put(localTrackedKey, data)
}

// recordDocs adds to set, for every changed document, the batch of
// operations that describes the change.
func (d *Device) recordDocs(headTree Hash, set map[string]Hash) error {
	var changed []string
	for p, h := range set {
		if h != "" && d.Mergers.Docs[path.Ext(p)] != nil {
			changed = append(changed, p)
		}
	}
	sort.Strings(changed)
	for _, p := range changed {
		m := d.Mergers.Docs[path.Ext(p)]
		data, err := d.Local.Get(set[p])
		if err != nil {
			return err
		}
		id := m.DocID(data)
		if !validDocID(id) {
			continue
		}
		var batches map[string][]byte
		if headTree != "" {
			if batches, err = d.Local.batches(headTree, id); err != nil {
				return err
			}
		}
		name, batch, ok := m.Record(d.ID, batches, data)
		if !ok || name == "" {
			continue
		}
		if set[opsPath(id, name)], err = d.Local.PutBlob(batch); err != nil {
			return err
		}
	}
	return nil
}

type pending struct {
	From Hash `json:"from"`
	To   Hash `json:"to"`
}

func (d *Device) treeOf(commit Hash) (Hash, error) {
	if commit == "" {
		return "", nil
	}
	c, err := d.Local.GetCommit(commit)
	if err != nil {
		return "", err
	}
	return c.Tree, nil
}

// visibleDiff is the difference between two commits' trees, without engine
// files.
func (d *Device) visibleDiff(from, to Hash) (map[string]Change, error) {
	ft, err := d.treeOf(from)
	if err != nil {
		return nil, err
	}
	tt, err := d.treeOf(to)
	if err != nil {
		return nil, err
	}
	diff, err := d.Local.Diff(ft, tt)
	if err != nil {
		return nil, err
	}
	for p := range diff {
		if strings.HasPrefix(p, SidecarDir) {
			delete(diff, p)
		}
	}
	return diff, nil
}

// apply moves the worktree from the current head to commit to. The intent
// is recorded first, so a crash in the middle is finished by recoverPending
// on the next start.
func (d *Device) apply(files Files, stats map[string]Stat, to Hash) (int, error) {
	diff, err := d.visibleDiff(d.head, to)
	if err != nil {
		return 0, err
	}
	write := map[string][]byte{}
	var remove []string
	for p, c := range diff {
		if c.To == "" {
			remove = append(remove, p)
			delete(files, p)
			continue
		}
		if write[p], err = d.Local.Get(c.To); err != nil {
			return 0, err
		}
		files[p] = c.To
	}
	sort.Strings(remove)
	if len(diff) > 0 {
		// Refuse to overwrite anything edited since the scan.
		cur, err := d.WT.List()
		if err != nil {
			return 0, err
		}
		for p := range diff {
			was, existed := stats[p]
			is, exists := cur[p]
			if existed != exists || was != is {
				return 0, ErrWorktreeChanged
			}
		}
		pd, _ := json.Marshal(pending{From: d.head, To: to})
		if err := d.Local.S.Put(localPendingKey, pd); err != nil {
			return 0, err
		}
		if err := d.WT.Apply(write, remove); err != nil {
			return 0, err
		}
		d.noteApplied(diff)
	}
	if err := d.setHead(to); err != nil {
		return 0, err
	}
	if err := d.saveTracked(files); err != nil {
		return 0, err
	}
	if len(diff) == 0 {
		return 0, nil
	}
	return len(diff), d.Local.S.Delete(localPendingKey)
}

// noteApplied records the files an apply just wrote in the stat cache, so
// the next scan does not read them all back. Only stats taken from the
// written files themselves are used: a file edited right after the apply
// has a different stat and is read again. It is an optimisation only; on
// any error the cache is left alone.
func (d *Device) noteApplied(diff map[string]Change) {
	wt, ok := d.WT.(interface{ Written() map[string]Stat })
	if !ok {
		return
	}
	written := wt.Written()
	if len(written) < 64 {
		return
	}
	index := map[string]indexEntry{}
	if data, err := d.Local.S.Get(localIndexKey); err == nil {
		json.Unmarshal(data, &index)
	}
	for p, c := range diff {
		st, ok := written[p]
		if c.To == "" || !ok {
			delete(index, p)
			continue
		}
		index[p] = indexEntry{Stat: st, Hash: c.To}
	}
	if data, err := json.Marshal(index); err == nil {
		d.Local.S.Put(localIndexKey, data)
	}
}

// recoverPending finishes an apply that a crash interrupted. Files that are
// still at their old or new version are brought to the new one; a file that
// is at neither was edited by the user and is left for the next commit.
func (d *Device) recoverPending() error {
	data, err := d.Local.S.Get(localPendingKey)
	if err == store.ErrNotFound {
		return nil
	} else if err != nil {
		return err
	}
	var pd pending
	if err := json.Unmarshal(data, &pd); err != nil {
		return err
	}
	diff, err := d.visibleDiff(pd.From, pd.To)
	if err != nil {
		return err
	}
	stats, err := d.WT.List()
	if err != nil {
		return err
	}
	write := map[string][]byte{}
	var remove []string
	for p, c := range diff {
		var cur Hash
		if _, ok := stats[p]; ok {
			b, err := d.WT.ReadFile(p)
			if err != nil {
				return err
			}
			cur = HashOf(b)
		}
		switch {
		case cur == c.To:
		case c.To == "" && cur == c.From:
			remove = append(remove, p)
		case c.To != "" && (cur == "" || cur == c.From):
			if write[p], err = d.Local.Get(c.To); err != nil {
				return err
			}
		}
	}
	sort.Strings(remove)
	if len(write)+len(remove) > 0 {
		if err := d.WT.Apply(write, remove); err != nil {
			return err
		}
	}
	if err := d.setHead(pd.To); err != nil {
		return err
	}
	return d.Local.S.Delete(localPendingKey)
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

	head    Hash
	tracked *tracked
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
	return d, d.recoverPending()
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
	files, stats, err := d.scan()
	if err != nil {
		return nil, err
	}
	known, err := d.loadTracked()
	if err != nil {
		return nil, err
	}
	set := map[string]Hash{}
	for p, h := range files {
		if known[p] != h {
			set[p] = h
		}
	}
	for p := range known {
		if _, ok := files[p]; !ok {
			set[p] = ""
		}
	}
	heads, err := d.remoteHeads()
	if err != nil {
		return nil, err
	}
	if len(set) > 0 {
		headTree, err := d.treeOf(d.head)
		if err != nil {
			return nil, err
		}
		if err := d.recordDocs(headTree, set); err != nil {
			return nil, err
		}
		tree, err := d.Local.Patch(headTree, set)
		if err != nil {
			return nil, err
		}
		c := &Commit{Tree: tree, Device: d.ID, Gen: 1, Time: d.Now()}
		if d.head != "" {
			hc, err := d.Local.GetCommit(d.head)
			if err != nil {
				return nil, err
			}
			c.Parents = []Hash{d.head}
			c.Gen = hc.Gen + 1
			c.Time = max(c.Time, hc.Time+1)
		}
		h, err := d.Local.PutCommit(c)
		if err != nil {
			return nil, err
		}
		if err := d.setHead(h); err != nil {
			return nil, err
		}
		if err := d.saveTracked(files); err != nil {
			return nil, err
		}
		res.Committed = true
	}

	// 2. Fetch every other device's latest head.
	candidates := map[Hash]bool{}
	if d.head != "" {
		candidates[d.head] = true
	}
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
	if len(frontier) == 0 {
		return res, nil // nothing here, nothing there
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
		if res.Changed, err = d.apply(files, stats, cur); err != nil {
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
	latest := map[string]string{}
	for _, k := range keys { // sorted: later generations overwrite earlier
		if parts := strings.Split(k, "/"); len(parts) == 3 {
			latest[parts[1]] = k
		}
	}
	out := map[string]Hash{}
	for dev, k := range latest {
		// The pointer's value is the commit hash; its name only orders it.
		v, err := d.Remote.Get(k)
		if err != nil {
			return nil, err
		}
		out[dev] = Hash(v)
	}
	return out, nil
}

// fetch copies commit h and everything it needs from the remote. Objects are
// stored children first, so an object present locally means its whole
// subgraph is present and the walk can stop there.
func (d *Device) fetch(h Hash) error {
	return copyCommit(Objects{d.Remote}, d.Local, d.Local, h)
}

// push is fetch in the other direction, followed by the head pointer.
func (d *Device) push(h Hash) error {
	if err := copyCommit(d.Local, Objects{d.Remote}, d.Local, h); err != nil {
		return err
	}
	c, err := d.Local.GetCommit(h)
	if err != nil {
		return err
	}
	return d.Remote.Put(fmt.Sprintf("%s%016x-%s", headPrefix(d.ID), c.Gen, h[:12]), []byte(h))
}

// transfers bounds how many objects are in flight at once. On a real
// network this, not CPU, decides how long a sync takes.
const transfers = 16

// copyCommit copies commit h and everything it needs from one store to the
// other. local is whichever of the two is on this device: what both sides
// already share is read there, not over the network.
func copyCommit(from, to, local Objects, h Hash) error {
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
	type gc struct {
		h    Hash
		gen  int64
		tree Hash
		base Hash // first parent commit, if any
	}
	var order []gc
	for _, p := range pending {
		c, err := from.GetCommit(p)
		if err != nil {
			return err
		}
		e := gc{h: p, gen: c.Gen, tree: c.Tree}
		if len(c.Parents) > 0 {
			e.base = c.Parents[0]
		}
		order = append(order, e)
	}
	sort.Slice(order, func(i, j int) bool { return order[i].gen < order[j].gen })
	cp := &copier{from: from, to: to, local: local, slots: make(chan struct{}, transfers)}
	for _, e := range order {
		// Every parent is at the destination by now, so only what differs
		// from a parent's tree can be missing.
		var base Hash
		if e.base != "" {
			pc, err := local.GetCommit(e.base)
			if err != nil {
				return err
			}
			base = pc.Tree
		}
		if err := cp.treeFrom(e.tree, base); err != nil {
			return err
		}
		if err := cp.object(e.h); err != nil {
			return err
		}
	}
	return nil
}

type copier struct {
	from, to Objects
	local    Objects
	slots    chan struct{}
}

// io runs f while holding one transfer slot. Callers never wait for other
// goroutines inside f, so slots cannot deadlock.
func (c *copier) io(f func() error) error {
	c.slots <- struct{}{}
	defer func() { <-c.slots }()
	return f()
}

// tree copies a tree: all children concurrently, then the tree object
// itself, so an object present at the destination always means its whole
// subgraph is present.
func (c *copier) tree(h Hash) error {
	var have bool
	var t *Tree
	err := c.io(func() (err error) {
		if have, err = c.to.Has(h); err != nil || have {
			return err
		}
		t, err = c.from.GetTree(h)
		return err
	})
	if err != nil || have {
		return err
	}
	errs := make(chan error, len(t.Entries))
	for _, e := range t.Entries {
		go func(e Entry) {
			if e.Dir {
				errs <- c.tree(e.Hash)
			} else {
				errs <- c.object(e.Hash)
			}
		}(e)
	}
	var first error
	for range t.Entries {
		if err := <-errs; err != nil && first == nil {
			first = err
		}
	}
	if first != nil {
		return first
	}
	return c.object(h)
}

// treeFrom copies tree h given that tree base is already complete at the
// destination: entries the two share are skipped without asking.
func (c *copier) treeFrom(h, base Hash) error {
	if h == base {
		return nil
	}
	if base == "" {
		return c.tree(h)
	}
	t, err := c.from.GetTree(h)
	if err != nil {
		return err
	}
	bt, err := c.local.GetTree(base)
	if err != nil {
		return err
	}
	known := make(map[string]Entry, len(bt.Entries))
	for _, e := range bt.Entries {
		known[e.Name] = e
	}
	var todo []func() error
	for _, e := range t.Entries {
		e, b := e, known[e.Name]
		switch {
		case b.Hash == e.Hash && b.Dir == e.Dir:
		case e.Dir && b.Dir:
			todo = append(todo, func() error { return c.treeFrom(e.Hash, b.Hash) })
		case e.Dir:
			todo = append(todo, func() error { return c.tree(e.Hash) })
		default:
			todo = append(todo, func() error { return c.object(e.Hash) })
		}
	}
	errs := make(chan error, len(todo))
	for _, f := range todo {
		go func(f func() error) { errs <- f() }(f)
	}
	var first error
	for range todo {
		if err := <-errs; err != nil && first == nil {
			first = err
		}
	}
	if first != nil {
		return first
	}
	return c.object(h)
}

func (c *copier) object(h Hash) error {
	return c.io(func() error {
		if ok, err := c.to.Has(h); err != nil || ok {
			return err
		}
		data, err := c.from.Get(h)
		if err != nil {
			return err
		}
		_, err = c.to.PutBlob(data)
		return err
	})
}
