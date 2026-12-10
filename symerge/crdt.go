package symerge

import (
	"encoding/json"
	"fmt"
	"sort"
)

// The block CRDT. A document is the result of a set of operations; two
// devices that hold the same set compute the same document, whatever order
// the operations arrived in. There is nothing to merge and no conflict
// state: syncing is taking the union of both sets.
//
// Operations are totally ordered by (Lamport, Device). Which of two
// operations happened first *causally* is answered by the version vector of
// the batch each came in.

// OpID orders all operations.
type OpID struct {
	L int64  `json:"l"`
	D string `json:"d"`
}

func (a OpID) Less(b OpID) bool {
	if a.L != b.L {
		return a.L < b.L
	}
	return a.D < b.D
}

const (
	opPut  = "put"  // create a block or replace its own fields and inline content
	opMove = "move" // place a block under a parent at a position
	opDel  = "del"  // delete a block
)

type Op struct {
	L     int64  `json:"l"`
	Kind  string `json:"k"`
	Block string `json:"b"`
	// Path is the block's ancestors when the op was made, nearest first. A
	// deletion of any of them that did not see this op is overruled by it.
	Path []string `json:"path,omitempty"`

	// put
	Own      json.RawMessage   `json:"own,omitempty"` // the node without Children
	ChildPos int               `json:"cp,omitempty"`  // where the Children key sits; -1: none
	Pre      []json.RawMessage `json:"pre,omitempty"` // non-block children before the blocks
	Post     []json.RawMessage `json:"post,omitempty"`

	// move
	Parent string `json:"p,omitempty"` // empty: this block is the document root
	Pos    string `json:"pos,omitempty"`
}

// Batch is the operations one device made in one step, with what that
// device had seen from every device (the highest Lamport per device) just
// before.
type Batch struct {
	Device string           `json:"device"`
	VV     map[string]int64 `json:"vv,omitempty"`
	Ops    []Op             `json:"ops"`
}

type opRef struct {
	Op
	id OpID
	vv map[string]int64
}

// saw reports whether the device that made o had already seen x.
func (o *opRef) saw(x *opRef) bool {
	if o.id.D == x.id.D {
		return x.id.L < o.id.L
	}
	return o.vv[x.id.D] >= x.id.L
}

// Set is a grow-only set of operations for one document.
type Set struct {
	ops map[OpID]*opRef
	vv  map[string]int64 // highest Lamport held per device
	max int64
}

func NewSet() *Set { return &Set{ops: map[OpID]*opRef{}, vv: map[string]int64{}} }

// Add merges a batch in. Adding the same batch again changes nothing.
func (s *Set) Add(b Batch) {
	for _, op := range b.Ops {
		id := OpID{op.L, b.Device}
		if s.ops[id] != nil {
			continue
		}
		s.ops[id] = &opRef{Op: op, id: id, vv: b.VV}
		if op.L > s.vv[b.Device] {
			s.vv[b.Device] = op.L
		}
		if op.L > s.max {
			s.max = op.L
		}
	}
}

func (s *Set) Len() int { return len(s.ops) }

type sblock struct {
	id  string
	own *opRef // latest put
	// eff is the block's content: the latest put, or, when puts did not see
	// each other, their merge. contrib are the puts it was made from.
	eff      *Op
	contrib  []*opRef
	puts     []*opRef
	conflict bool   // concurrent puts changed the same thing; the later ID won
	place    *opRef // latest move that took effect
	del      *opRef // latest deletion that stands
	children []string
}

func (b *sblock) parent() string {
	if b.place == nil {
		return ""
	}
	return b.place.Parent
}

func (b *sblock) deleted() bool {
	if b.del == nil {
		return false
	}
	// A later put or move brings a deleted block back (undo, paste).
	if b.own != nil && b.del.id.Less(b.own.id) {
		return false
	}
	if b.place != nil && b.del.id.Less(b.place.id) {
		return false
	}
	return true
}

// State is the document a Set describes.
type State struct {
	Root   string
	blocks map[string]*sblock
}

// Materialize computes the document. It is a pure function of the set.
func (s *Set) Materialize() *State {
	sorted := make([]*opRef, 0, len(s.ops))
	for _, o := range s.ops {
		sorted = append(sorted, o)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].id.Less(sorted[j].id) })

	// An edit beats a deletion it did not see: find, for every block, the
	// non-delete ops that concern it or something beneath it.
	concerns := map[string][]*opRef{}
	for _, o := range sorted {
		if o.Kind == opDel {
			continue
		}
		concerns[o.Block] = append(concerns[o.Block], o)
		for _, a := range o.Path {
			concerns[a] = append(concerns[a], o)
		}
	}
	overruled := func(d *opRef) bool {
		for _, e := range concerns[d.Block] {
			if !d.saw(e) && !e.saw(d) {
				return true
			}
		}
		return false
	}

	st := &State{blocks: map[string]*sblock{}}
	get := func(id string) *sblock {
		b := st.blocks[id]
		if b == nil {
			b = &sblock{id: id}
			st.blocks[id] = b
		}
		return b
	}
	for _, o := range sorted {
		b := get(o.Block)
		switch o.Kind {
		case opPut:
			st.put(b, o)
		case opMove:
			if o.Parent == "" {
				if st.Root == "" {
					st.Root = o.Block
				}
				if st.Root == o.Block {
					b.place = o
				}
				continue
			}
			// Skip a move that would put a block beneath itself. Every
			// device replays in the same order, so all skip the same ones.
			loop := false
			seen := 0
			for cur := o.Parent; cur != ""; cur = get(cur).parent() {
				if cur == o.Block {
					loop = true
					break
				}
				if seen++; seen > len(s.ops) {
					loop = true
					break
				}
			}
			if !loop && o.Block != st.Root {
				b.place = o
			}
		case opDel:
			if !overruled(o) {
				b.del = o
			}
		}
	}
	for _, b := range st.blocks {
		if b.own == nil || b.place == nil || b.deleted() || b.id == st.Root {
			continue
		}
		if p := st.blocks[b.parent()]; p != nil {
			p.children = append(p.children, b.id)
		}
	}
	for _, b := range st.blocks {
		kids := b.children
		sort.Slice(kids, func(i, j int) bool {
			x, y := st.blocks[kids[i]].place, st.blocks[kids[j]].place
			if x.Pos != y.Pos {
				return x.Pos < y.Pos
			}
			return x.id.Less(y.id)
		})
	}
	return st
}

// put folds one more put into a block. A put that saw everything the
// current content was made from replaces it. Otherwise the two are merged
// against the latest version the newcomer did see: attributes key by key,
// inline content token by token.
func (st *State) put(b *sblock, o *opRef) {
	defer func() {
		b.own = o
		b.puts = append(b.puts, o)
	}()
	sawAll := true
	for _, c := range b.contrib {
		if !o.saw(c) {
			sawAll = false
			break
		}
	}
	if b.eff == nil || sawAll {
		b.eff, b.contrib, b.conflict = &o.Op, []*opRef{o}, false
		return
	}
	var anc *Op
	for i := len(b.puts) - 1; i >= 0; i-- {
		if o.saw(b.puts[i]) {
			anc = &b.puts[i].Op
			break
		}
	}
	merged := *b.eff
	m := &merger{}
	var ancOwn *value
	var ancPre []json.RawMessage
	if anc != nil {
		ancOwn, _ = parse(anc.Own)
		ancPre = anc.Pre
	}
	newOwn, err1 := parse(o.Own)
	curOwn, err2 := parse(b.eff.Own)
	if err1 != nil || err2 != nil {
		b.eff, b.conflict = &o.Op, true
		b.contrib = append(b.contrib, o)
		return
	}
	merged.Own = json.RawMessage(m.mergeObject(ancOwn, newOwn, curOwn, 0).String())
	merged.ChildPos = o.ChildPos
	merged.Post = o.Post
	conflict := m.lossy || !sameRaw(o.Post, b.eff.Post)
	if pre, c, ok := mergeInline(ancPre, o.Pre, b.eff.Pre); ok {
		merged.Pre = pre
		conflict = conflict || c
	} else {
		merged.Pre = o.Pre
		conflict = conflict || !sameRaw(o.Pre, b.eff.Pre)
	}
	b.eff = &merged
	b.contrib = append(b.contrib, o)
	b.conflict = b.conflict || conflict
}

func sameRaw(a, b []json.RawMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if string(a[i]) != string(b[i]) {
			return false
		}
	}
	return true
}

// Conflicts returns the visible blocks where concurrent edits collided and
// one side's change is not in the document.
func (st *State) Conflicts() []string {
	var out []string
	for id := range st.visible() {
		if st.blocks[id].conflict {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// visible returns the blocks reachable from the root, with their ancestors
// (nearest first).
func (st *State) visible() map[string][]string {
	out := map[string][]string{}
	if st.Root == "" || st.blocks[st.Root] == nil || st.blocks[st.Root].own == nil {
		return out
	}
	var walk func(id string, path []string)
	walk = func(id string, path []string) {
		out[id] = path
		sub := append([]string{id}, path...)
		for _, c := range st.blocks[id].children {
			walk(c, sub)
		}
	}
	walk(st.Root, nil)
	return out
}

// Render writes the document in the style of like (indentation, final
// newline). It returns nil for an empty state.
func (st *State) Render(like []byte) []byte {
	if len(st.visible()) == 0 {
		return nil
	}
	var build func(id string) *value
	build = func(id string) *value {
		b := st.blocks[id]
		own, err := parse(b.eff.Own)
		if err != nil {
			return &value{kind: 'o'}
		}
		if b.eff.ChildPos < 0 && len(b.children) == 0 {
			return own
		}
		arr := &value{kind: 'a'}
		for _, raw := range b.eff.Pre {
			if v, err := parse(raw); err == nil {
				arr.vals = append(arr.vals, v)
			}
		}
		for _, c := range b.children {
			arr.vals = append(arr.vals, build(c))
		}
		for _, raw := range b.eff.Post {
			if v, err := parse(raw); err == nil {
				arr.vals = append(arr.vals, v)
			}
		}
		pos := b.eff.ChildPos
		if pos < 0 || pos > len(own.keys) {
			pos = len(own.keys)
		}
		out := &value{kind: 'o'}
		out.keys = append(append(append([]string{}, own.keys[:pos]...), "Children"), own.keys[pos:]...)
		out.vals = append(append(append([]*value{}, own.vals[:pos]...), arr), own.vals[pos:]...)
		return out
	}
	return render(build(st.Root), like)
}

// Replica is one device's view of a document: the set plus the means to
// turn the device's own edits into operations.
type Replica struct {
	Device string
	Set    *Set
}

func NewReplica(device string) *Replica { return &Replica{Device: device, Set: NewSet()} }

// ErrUnsupported means the document has a shape the block CRDT does not
// model (non-block nodes between block children); callers fall back to the
// three-way merge.
var ErrUnsupported = fmt.Errorf("symerge: document shape not supported by the block CRDT")

// Ingest turns "the document now reads doc" into operations, by comparing
// with what the set currently describes. It adds them to the set and
// returns them as a batch to hand to other devices; the batch has no ops
// when nothing changed.
func (r *Replica) Ingest(docBytes []byte) (Batch, error) {
	d, err := extract(docBytes)
	if err != nil {
		return Batch{}, err
	}
	st := r.Set.Materialize()
	if st.Root != "" && st.Root != d.root {
		return Batch{}, fmt.Errorf("symerge: document root changed from %s to %s", st.Root, d.root)
	}
	vis := st.visible()
	batch := Batch{Device: r.Device, VV: map[string]int64{}}
	for dev, l := range r.Set.vv {
		batch.VV[dev] = l
	}
	next := r.Set.max
	emit := func(op Op) {
		next++
		op.L = next
		batch.Ops = append(batch.Ops, op)
	}

	var walk func(id string, path []string) error
	walk = func(id string, path []string) error {
		nb := d.blocks[id]
		// Split the children into leading non-blocks, blocks, trailing
		// non-blocks.
		var pre, post []json.RawMessage
		var kids []string
		for _, k := range nb.seq {
			switch {
			case !isLit(k):
				if len(post) > 0 {
					return ErrUnsupported
				}
				kids = append(kids, k)
			case len(kids) == 0:
				pre = append(pre, json.RawMessage(d.lits[k].String()))
			default:
				post = append(post, json.RawMessage(d.lits[k].String()))
			}
		}
		put := Op{Kind: opPut, Block: id, Path: path, Own: json.RawMessage(nb.own.String()),
			ChildPos: nb.childPos, Pre: pre, Post: post}
		old := st.blocks[id]
		_, wasVisible := vis[id]
		if !wasVisible || old.eff == nil || !samePut(old.eff, &put) {
			emit(put)
		}
		if id == d.root && (!wasVisible || old.place == nil) {
			emit(Op{Kind: opMove, Block: id})
		}

		// Place the children. Those already here, in an order that still
		// holds, keep their position; the rest get one between neighbours.
		type cur struct {
			pos string
			id  OpID
			ok  bool
		}
		at := make([]cur, len(kids))
		for i, k := range kids {
			if ob := st.blocks[k]; ob != nil && ob.place != nil && ob.place.Parent == id {
				if _, v := vis[k]; v {
					at[i] = cur{ob.place.Pos, ob.place.id, true}
				}
			}
		}
		less := func(a, b cur) bool {
			if a.pos != b.pos {
				return a.pos < b.pos
			}
			return a.id.Less(b.id)
		}
		keep := longestIncreasing(len(kids), func(i int) bool { return at[i].ok }, func(i, j int) bool { return less(at[i], at[j]) })
		var last cur
		sub := append([]string{id}, path...)
		for i, k := range kids {
			if keep[i] && less(last, at[i]) {
				last = at[i]
			} else {
				bound := ""
				for j := i + 1; j < len(kids); j++ {
					if keep[j] && at[j].pos > last.pos {
						bound = at[j].pos
						break
					}
				}
				pos := between(last.pos, bound)
				emit(Op{Kind: opMove, Block: k, Path: sub, Parent: id, Pos: pos})
				last = cur{pos: pos, id: OpID{next, r.Device}}
			}
			if err := walk(k, sub); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(d.root, nil); err != nil {
		return Batch{}, err
	}
	var gone []string
	for id := range vis {
		if d.blocks[id] == nil {
			gone = append(gone, id)
		}
	}
	sort.Strings(gone)
	for _, id := range gone {
		emit(Op{Kind: opDel, Block: id})
	}
	r.Set.Add(batch)
	return batch, nil
}

func samePut(a, b *Op) bool {
	if string(a.Own) != string(b.Own) || a.ChildPos != b.ChildPos || len(a.Pre) != len(b.Pre) || len(a.Post) != len(b.Post) {
		return false
	}
	for i := range a.Pre {
		if string(a.Pre[i]) != string(b.Pre[i]) {
			return false
		}
	}
	for i := range a.Post {
		if string(a.Post[i]) != string(b.Post[i]) {
			return false
		}
	}
	return true
}

// longestIncreasing marks a longest subsequence of the eligible indexes
// that is strictly increasing under less.
func longestIncreasing(n int, eligible func(int) bool, less func(i, j int) bool) []bool {
	var tails []int // tails[k]: index ending the best run of length k+1
	prev := make([]int, n)
	for i := 0; i < n; i++ {
		if !eligible(i) {
			continue
		}
		k := sort.Search(len(tails), func(k int) bool { return !less(tails[k], i) })
		prev[i] = -1
		if k > 0 {
			prev[i] = tails[k-1]
		}
		if k == len(tails) {
			tails = append(tails, i)
		} else {
			tails[k] = i
		}
	}
	keep := make([]bool, n)
	if len(tails) > 0 {
		for i := tails[len(tails)-1]; i >= 0; i = prev[i] {
			keep[i] = true
		}
	}
	return keep
}
