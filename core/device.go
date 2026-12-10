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
)

// scan hashes the worktree, reading only files whose stat changed since the
// last scan.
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
	for p, st := range stats {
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
			e = indexEntry{Stat: st, Hash: h}
		} else if ok, err := d.Local.Has(e.Hash); err != nil {
			return nil, nil, err
		} else if !ok {
			return nil, nil, fmt.Errorf("core: index names missing object %s for %s", e.Hash, p)
		}
		files[p] = e.Hash
		index[p] = e
	}
	if err := d.recordDocs(files); err != nil {
		return nil, nil, err
	}
	data, err := json.Marshal(index)
	if err != nil {
		return nil, nil, err
	}
	return files, stats, d.Local.S.Put(localIndexKey, data)
}

// recordDocs carries the sidecar files of the current head into files and
// records, for every document that changed since the head, the operations
// that describe the change.
func (d *Device) recordDocs(files Files) error {
	headFiles := Files{}
	if d.head != "" {
		c, err := d.Local.GetCommit(d.head)
		if err != nil {
			return err
		}
		if headFiles, err = d.Local.Files(c.Tree); err != nil {
			return err
		}
	}
	for p, h := range headFiles {
		if strings.HasPrefix(p, SidecarDir) {
			files[p] = h
		}
	}
	var changed []string
	for p, h := range files {
		if d.Mergers.Docs[path.Ext(p)] != nil && !strings.HasPrefix(p, SidecarDir) && headFiles[p] != h {
			changed = append(changed, p)
		}
	}
	sort.Strings(changed)
	// Index the batch files by document once, not once per changed document.
	byDoc := map[string]map[string]Hash{}
	if len(changed) > 0 {
		prefix := SidecarDir + "ops/"
		for p, h := range files {
			if !strings.HasPrefix(p, prefix) {
				continue
			}
			if i := strings.IndexByte(p[len(prefix):], '/'); i > 0 {
				id := p[len(prefix) : len(prefix)+i]
				if byDoc[id] == nil {
					byDoc[id] = map[string]Hash{}
				}
				byDoc[id][p[len(prefix)+i+1:]] = h
			}
		}
	}
	for _, p := range changed {
		m := d.Mergers.Docs[path.Ext(p)]
		data, err := d.Local.Get(files[p])
		if err != nil {
			return err
		}
		id := m.DocID(data)
		if id == "" {
			continue
		}
		batches := map[string][]byte{}
		for name, h := range byDoc[id] {
			if batches[name], err = d.Local.Get(h); err != nil {
				return err
			}
		}
		name, batch, ok := m.Record(d.ID, batches, data)
		if !ok || name == "" {
			continue
		}
		if files[opsDir(id)+name], err = d.Local.PutBlob(batch); err != nil {
			return err
		}
	}
	return nil
}

type pending struct {
	From Hash `json:"from"`
	To   Hash `json:"to"`
}

// apply moves the worktree from the tree of commit from to the tree of
// commit to. The intent is recorded first, so a crash in the middle is
// finished by recoverPending on the next start.
func (d *Device) apply(localFiles Files, stats map[string]Stat, to Hash) (int, error) {
	cc, err := d.Local.GetCommit(to)
	if err != nil {
		return 0, err
	}
	target, err := d.Local.Files(cc.Tree)
	if err != nil {
		return 0, err
	}
	write := map[string][]byte{}
	var remove []string
	for p, h := range target {
		if localFiles[p] != h && !strings.HasPrefix(p, SidecarDir) {
			if write[p], err = d.Local.Get(h); err != nil {
				return 0, err
			}
		}
	}
	for p := range localFiles {
		if _, ok := target[p]; !ok && !strings.HasPrefix(p, SidecarDir) {
			remove = append(remove, p)
		}
	}
	sort.Strings(remove)
	if len(write)+len(remove) == 0 {
		return 0, d.setHead(to)
	}
	// Refuse to overwrite anything edited since the scan.
	if stats != nil {
		cur, err := d.WT.List()
		if err != nil {
			return 0, err
		}
		touched := append([]string{}, remove...)
		for p := range write {
			touched = append(touched, p)
		}
		for _, p := range touched {
			was, existed := stats[p]
			is, exists := cur[p]
			if existed != exists || was != is {
				return 0, ErrWorktreeChanged
			}
		}
	}
	pd, _ := json.Marshal(pending{From: d.head, To: to})
	if err := d.Local.S.Put(localPendingKey, pd); err != nil {
		return 0, err
	}
	if err := d.WT.Apply(write, remove); err != nil {
		return 0, err
	}
	if err := d.setHead(to); err != nil {
		return 0, err
	}
	return len(write) + len(remove), d.Local.S.Delete(localPendingKey)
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
	fromFiles := Files{}
	if pd.From != "" {
		c, err := d.Local.GetCommit(pd.From)
		if err != nil {
			return err
		}
		if fromFiles, err = d.Local.Files(c.Tree); err != nil {
			return err
		}
	}
	c, err := d.Local.GetCommit(pd.To)
	if err != nil {
		return err
	}
	toFiles, err := d.Local.Files(c.Tree)
	if err != nil {
		return err
	}
	stats, err := d.WT.List()
	if err != nil {
		return err
	}
	write := map[string][]byte{}
	var remove []string
	current := func(p string) (Hash, error) {
		if _, ok := stats[p]; !ok {
			return "", nil
		}
		b, err := d.WT.ReadFile(p)
		return HashOf(b), err
	}
	for p, h := range toFiles {
		if strings.HasPrefix(p, SidecarDir) {
			continue
		}
		cur, err := current(p)
		if err != nil {
			return err
		}
		if cur != h && (cur == "" || cur == fromFiles[p]) {
			if write[p], err = d.Local.Get(h); err != nil {
				return err
			}
		}
	}
	for p, h := range fromFiles {
		if _, ok := toFiles[p]; ok || strings.HasPrefix(p, SidecarDir) {
			continue
		}
		cur, err := current(p)
		if err != nil {
			return err
		}
		if cur == h {
			remove = append(remove, p)
		}
	}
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
	heads, err := d.remoteHeads()
	if err != nil {
		return nil, err
	}
	// A brand-new device with an empty worktree has nothing to say yet: it
	// adopts what is there instead of committing "nothing".
	adopt := headCommit == nil && len(files) == 0 && len(heads) > 0
	if !adopt && (headCommit == nil || headCommit.Tree != tree) {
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
		return res, nil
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
		if res.Changed, err = d.apply(localFiles, stats, cur); err != nil {
			return nil, err
		}
	}

	// 5. Publish: objects first, the head pointer last, so a reader never
	// sees a head whose objects are missing.
	if d.head != "" && heads[d.ID] != d.head {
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
	return d.Remote.Put(fmt.Sprintf("%s%016x-%s", headPrefix(d.ID), c.Gen, h[:12]), []byte(h))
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
