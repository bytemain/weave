package symerge

import (
	"bytes"
	"fmt"
	"sort"
)

// block is one node that carries a block ID, cut out of the tree: its own
// fields (everything except Children), where it sits, and its child sequence.
type block struct {
	id       string
	own      *value // the node without its Children key
	childPos int    // index of the Children key in the node, -1 if absent
	parent   string
	// seq is the ordered child keys: a block ID, or "lit:..." for a child
	// node without an ID (inline content, markers), found in lits.
	seq       []string
	container bool // at least one child is a block
	content   string
}

type doc struct {
	root   string
	blocks map[string]*block
	lits   map[string]*value
}

func blockID(n *value) string {
	id, _ := n.get("Properties").get("id").str()
	return id
}

func extract(data []byte) (*doc, error) {
	if data == nil {
		return &doc{blocks: map[string]*block{}, lits: map[string]*value{}}, nil
	}
	root, err := parse(data)
	if err != nil {
		return nil, err
	}
	d := &doc{root: blockID(root), blocks: map[string]*block{}, lits: map[string]*value{}}
	if root.kind != 'o' || d.root == "" {
		return nil, fmt.Errorf("symerge: document root has no block ID")
	}
	var walk func(n *value, parent string) error
	walk = func(n *value, parent string) error {
		id := blockID(n)
		if d.blocks[id] != nil {
			return fmt.Errorf("symerge: duplicate block ID %s", id)
		}
		b := &block{id: id, parent: parent, childPos: -1}
		for i, k := range n.keys {
			if k == "Children" {
				b.childPos = i
			}
		}
		b.own = n.with("Children", nil)
		d.blocks[id] = b
		children := n.get("Children")
		if children == nil || children.kind != 'a' {
			if children != nil {
				return fmt.Errorf("symerge: Children of %s is not an array", id)
			}
			return nil
		}
		b.content = children.String()
		seen := map[string]int{}
		for _, c := range children.vals {
			if c.kind == 'o' && blockID(c) != "" {
				b.container = true
				b.seq = append(b.seq, blockID(c))
				if err := walk(c, id); err != nil {
					return err
				}
				continue
			}
			s := c.String()
			key := fmt.Sprintf("lit:%s#%d", s, seen[s])
			seen[s]++
			d.lits[key] = c
			b.seq = append(b.seq, key)
		}
		return nil
	}
	return d, walk(root, "")
}

func isLit(key string) bool { return len(key) > 4 && key[:4] == "lit:" }

// Merge merges two versions of a .sy document that both changed since base
// (nil when there was none). first wins where both changed the same thing.
// lossy reports that such a collision happened, so the caller can keep
// second's whole version available. ok is false when the inputs cannot be
// merged structurally at all.
func Merge(base, first, second []byte) (merged []byte, lossy, ok bool) {
	b, err := extract(base)
	if err != nil {
		return nil, false, false
	}
	f, err := extract(first)
	if err != nil {
		return nil, false, false
	}
	s, err := extract(second)
	if err != nil {
		return nil, false, false
	}
	if f.root != s.root || (b.root != "" && b.root != f.root) {
		return nil, false, false
	}
	m := &merger{b: b, f: f, s: s}
	out, ok := m.run()
	if !ok {
		return nil, false, false
	}
	return render(out, first), m.lossy, true
}

type merger struct {
	b, f, s *doc
	lossy   bool
	exists  map[string]bool
	parent  map[string]string
}

// touched returns the blocks a side changed relative to base, with all their
// ancestors on that side: deleting any of them elsewhere would lose an edit.
func (m *merger) touched(d *doc) map[string]bool {
	t := map[string]bool{}
	for id, blk := range d.blocks {
		old := m.b.blocks[id]
		changed := old == nil || old.parent != blk.parent || old.own.String() != blk.own.String() ||
			old.content != blk.content
		if !changed {
			continue
		}
		for cur := id; cur != "" && !t[cur]; cur = d.blocks[cur].parent {
			t[cur] = true
		}
	}
	return t
}

func pick3(base, first, second string) (res string, conflict bool) {
	switch {
	case first == second:
		return first, false
	case first == base:
		return second, false
	case second == base:
		return first, false
	}
	return first, true
}

func (m *merger) run() (*value, bool) {
	tf, ts := m.touched(m.f), m.touched(m.s)
	ids := map[string]bool{}
	for _, d := range []*doc{m.b, m.f, m.s} {
		for id := range d.blocks {
			ids[id] = true
		}
	}
	// Which blocks survive.
	m.exists = map[string]bool{}
	for id := range ids {
		inB, inF, inS := m.b.blocks[id] != nil, m.f.blocks[id] != nil, m.s.blocks[id] != nil
		switch {
		case inF && inS:
			m.exists[id] = true
		case !inB:
			m.exists[id] = inF || inS
		case inF: // second deleted it; it stays only if first edited it
			m.exists[id] = tf[id]
		case inS:
			m.exists[id] = ts[id]
		}
	}
	root := m.f.root
	// Where each surviving block sits.
	m.parent = map[string]string{}
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		if m.exists[id] {
			sorted = append(sorted, id)
		}
	}
	sort.Strings(sorted)
	for _, id := range sorted {
		if id == root {
			continue
		}
		m.parent[id] = m.choose(id, root)
	}
	// Concurrent moves can form a loop (A under B here, B under A there).
	// Send the blocks of a loop back to where base, then first, had them.
	for pass := 0; ; pass++ {
		loop := m.findLoop(sorted, root)
		if loop == nil {
			break
		}
		if pass > 2 {
			return nil, false
		}
		m.lossy = true
		for _, id := range loop {
			var p string
			if blk := m.b.blocks[id]; pass == 0 && blk != nil && m.exists[blk.parent] {
				p = blk.parent
			} else if blk := m.f.blocks[id]; pass <= 1 && blk != nil && m.exists[blk.parent] {
				p = blk.parent
			} else {
				p = root
			}
			m.parent[id] = p
		}
	}
	children := map[string][]string{}
	for _, id := range sorted {
		if id != root {
			children[m.parent[id]] = append(children[m.parent[id]], id)
		}
	}
	var build func(id string) *value
	build = func(id string) *value {
		own, pos := m.own(id)
		seq, keep := m.sequence(id, children[id])
		if !keep {
			return own
		}
		arr := &value{kind: 'a'}
		for _, k := range seq {
			if isLit(k) {
				arr.vals = append(arr.vals, m.lit(k))
			} else {
				arr.vals = append(arr.vals, build(k))
			}
		}
		// Put Children back where the node had it.
		out := &value{kind: 'o'}
		if pos < 0 || pos > len(own.keys) {
			pos = len(own.keys)
		}
		out.keys = append(append(append([]string{}, own.keys[:pos]...), "Children"), own.keys[pos:]...)
		out.vals = append(append(append([]*value{}, own.vals[:pos]...), arr), own.vals[pos:]...)
		return out
	}
	return build(root), true
}

func (m *merger) lit(key string) *value {
	if v := m.f.lits[key]; v != nil {
		return v
	}
	if v := m.s.lits[key]; v != nil {
		return v
	}
	return m.b.lits[key]
}

// choose picks the parent of a surviving block, then makes sure that parent
// survives too.
func (m *merger) choose(id, root string) string {
	bb, fb, sb := m.b.blocks[id], m.f.blocks[id], m.s.blocks[id]
	var cands []string
	switch {
	case fb != nil && sb != nil:
		base := ""
		if bb != nil {
			base = bb.parent
		}
		p, conflict := pick3(base, fb.parent, sb.parent)
		if conflict {
			m.lossy = true
		}
		cands = []string{p, fb.parent, sb.parent}
	case fb != nil:
		cands = []string{fb.parent}
	default:
		cands = []string{sb.parent}
	}
	if bb != nil {
		cands = append(cands, bb.parent)
	}
	for _, p := range cands {
		if m.exists[p] {
			return p
		}
	}
	// Climb the side that has the block until something survives.
	for _, d := range []*doc{m.f, m.s, m.b} {
		for cur := d.blocks[id]; cur != nil; cur = d.blocks[cur.parent] {
			if m.exists[cur.parent] {
				return cur.parent
			}
		}
	}
	return root
}

func (m *merger) findLoop(ids []string, root string) []string {
	state := map[string]int{root: 2} // 1 = on the current path, 2 = reaches root
	for _, start := range ids {
		var path []string
		cur := start
		for state[cur] == 0 {
			state[cur] = 1
			path = append(path, cur)
			cur = m.parent[cur]
		}
		if state[cur] == 1 { // came back onto our own path
			for i, id := range path {
				if id == cur {
					loop := append([]string{}, path[i:]...)
					sort.Strings(loop)
					return loop
				}
			}
		}
		for _, id := range path {
			state[id] = 2
		}
	}
	return nil
}

// own merges a block's own fields key by key (and Properties one level
// deeper), so an attribute change on one side and a text change on the other
// both survive.
func (m *merger) own(id string) (*value, int) {
	bb, fb, sb := m.b.blocks[id], m.f.blocks[id], m.s.blocks[id]
	switch {
	case fb == nil:
		return sb.own, sb.childPos
	case sb == nil:
		return fb.own, fb.childPos
	}
	pos := fb.childPos
	if pos < 0 {
		pos = sb.childPos
	}
	var base *value
	if bb != nil {
		base = bb.own
	}
	return m.mergeObject(base, fb.own, sb.own, 0), pos
}

func (m *merger) mergeObject(base, first, second *value, depth int) *value {
	if first.String() == second.String() {
		return first
	}
	if base != nil && base.String() == first.String() {
		return second
	}
	if base != nil && base.String() == second.String() {
		return first
	}
	if first.kind != 'o' || second.kind != 'o' || depth > 1 {
		m.lossy = true
		return first
	}
	out := &value{kind: 'o'}
	add := func(k string, v *value) {
		out.keys = append(out.keys, k)
		out.vals = append(out.vals, v)
	}
	done := map[string]bool{}
	var baseKeys []string
	if base != nil && base.kind == 'o' {
		baseKeys = base.keys
	}
	for _, k := range mergeOrder(baseKeys, first.keys, second.keys, true, true) {
		if done[k] {
			continue
		}
		done[k] = true
		bv, fv, sv := base.get(k), first.get(k), second.get(k)
		switch {
		case fv != nil && sv != nil:
			if k == "updated" && depth == 1 { // the later edit time is the true one
				if fv.String() < sv.String() {
					fv = sv
				}
				add(k, fv)
				continue
			}
			add(k, m.mergeObject(bv, fv, sv, depth+1))
		case fv != nil: // second lacks it: removed there, or added here
			if bv == nil || bv.String() != fv.String() {
				add(k, fv)
			}
		default:
			if bv == nil || bv.String() != sv.String() {
				add(k, sv)
			}
		}
	}
	return out
}

// sequence returns the merged child keys of a block. members are the blocks
// whose merged parent is this block. keep is false when the node should have
// no Children key at all.
func (m *merger) sequence(id string, members []string) ([]string, bool) {
	bb, fb, sb := m.b.blocks[id], m.f.blocks[id], m.s.blocks[id]
	container := len(members) > 0
	for _, blk := range []*block{bb, fb, sb} {
		if blk != nil && blk.container {
			container = true
		}
	}
	if !container {
		// Inline content is one unit: merging two edits of the same
		// paragraph token by token would produce text nobody wrote.
		var src *block
		switch {
		case fb == nil:
			src = sb
		case sb == nil:
			src = fb
		default:
			base := ""
			if bb != nil {
				base = bb.content
			}
			res, conflict := pick3(base, fb.content, sb.content)
			if conflict {
				m.lossy = true
			}
			src = fb
			if res != fb.content {
				src = sb
			}
		}
		return src.seq, src.childPos >= 0
	}
	in := func(blk *block) map[string]bool {
		set := map[string]bool{}
		if blk != nil {
			for _, k := range blk.seq {
				set[k] = true
			}
		}
		return set
	}
	inB, inF, inS := in(bb), in(fb), in(sb)
	isMember := map[string]bool{}
	for _, k := range members {
		isMember[k] = true
	}
	keepKey := func(k string) bool {
		if !isLit(k) {
			return isMember[k]
		}
		switch {
		case fb == nil:
			return inS[k]
		case sb == nil:
			return inF[k]
		case inF[k] && inS[k]:
			return true
		case inB[k]:
			return false // one side removed it
		}
		return true // one side added it
	}
	filter := func(blk *block) []string {
		var out []string
		if blk != nil {
			for _, k := range blk.seq {
				if keepKey(k) {
					out = append(out, k)
				}
			}
		}
		return out
	}
	res := mergeOrder(filter(bb), filter(fb), filter(sb), fb != nil, sb != nil)
	have := map[string]bool{}
	for _, k := range res {
		have[k] = true
	}
	for _, k := range members { // placed here by a fallback: append in ID order
		if !have[k] {
			res = append(res, k)
			have[k] = true
		}
	}
	return res, true
}

// mergeOrder merges two orderings of (mostly) the same keys. The lists hold
// only keys that survive the merge.
//
// The keys neither side moved keep their base order and form the backbone.
// Every other key (new on a side, or moved by it) is placed after the
// backbone key it follows on the side that put it there. A key both sides
// moved goes where first put it. Where both sides put keys after the same
// backbone key, each side's keys stay together in their own order and the
// group whose first key is smaller goes first, so that the result does not
// depend on which side is called first.
func mergeOrder(bl, fl, sl []string, hasFirst, hasSecond bool) []string {
	if !hasFirst {
		return append([]string{}, sl...)
	}
	if !hasSecond {
		return append([]string{}, fl...)
	}
	basePos := make(map[string]int, len(bl))
	for i, k := range bl {
		basePos[k] = i
	}
	fs, ss := stableKeys(fl, basePos), stableKeys(sl, basePos)
	backbone := map[string]bool{}
	for k := range fs {
		if ss[k] {
			backbone[k] = true
		}
	}
	inFirst := make(map[string]bool, len(fl))
	for _, k := range fl {
		inFirst[k] = true
	}
	inSecond := make(map[string]bool, len(sl))
	for _, k := range sl {
		inSecond[k] = true
	}
	anchorsOf := func(l []string) map[string]string {
		m := make(map[string]string, len(l))
		anchor := ""
		for _, k := range l {
			if backbone[k] {
				anchor = k
			} else {
				m[k] = anchor
			}
		}
		return m
	}
	fa, sa := anchorsOf(fl), anchorsOf(sl)
	// Who places a key that is not on the backbone: its only holder; else
	// the side that moved it; when both moved it to the same place, both
	// ("agreed"); when to different places, the side that put it further
	// forward.
	const (
		byFirst = iota
		bySecond
		agreed
	)
	placer := func(k string) int {
		switch {
		case !inSecond[k]:
			return byFirst
		case !inFirst[k]:
			return bySecond
		case !fs[k] && ss[k]:
			return byFirst
		case fs[k] && !ss[k]:
			return bySecond
		case fa[k] == sa[k]:
			return agreed
		case fa[k] < sa[k]:
			return byFirst
		}
		return bySecond
	}
	// What goes after one backbone key: the agreed keys, and around them
	// each side's own keys, filed under the agreed key they follow.
	type gap struct {
		agreedF, agreedS []string
		f, s             map[string][]string
	}
	gaps := map[string]*gap{}
	at := func(anchor string) *gap {
		g := gaps[anchor]
		if g == nil {
			g = &gap{f: map[string][]string{}, s: map[string][]string{}}
			gaps[anchor] = g
		}
		return g
	}
	file := func(l []string, anchors map[string]string, mine int, first bool) {
		sub, last := "", ""
		for _, k := range l {
			if backbone[k] {
				sub, last = "", k
				continue
			}
			if anchors[k] != last {
				continue
			}
			g := at(last)
			switch placer(k) {
			case agreed:
				sub = k
				if first {
					g.agreedF = append(g.agreedF, k)
				} else {
					g.agreedS = append(g.agreedS, k)
				}
			case mine:
				if first {
					g.f[sub] = append(g.f[sub], k)
				} else {
					g.s[sub] = append(g.s[sub], k)
				}
			}
		}
	}
	file(fl, fa, byFirst, true)
	file(sl, sa, bySecond, false)
	res := make([]string, 0, len(fl)+len(sl))
	emit := func(anchor string) {
		g := gaps[anchor]
		if g == nil {
			return
		}
		sub := func(k string) {
			f, s := g.f[k], g.s[k]
			if len(f) > 0 && len(s) > 0 && s[0] < f[0] {
				f, s = s, f
			}
			res = append(res, f...)
			res = append(res, s...)
		}
		// The agreed keys keep their order if the sides have them in the
		// same order, and go by ID otherwise.
		order := g.agreedF
		if !equalOrder(g.agreedF, g.agreedS) {
			order = append([]string{}, g.agreedF...)
			sort.Strings(order)
		}
		sub("")
		for _, k := range order {
			res = append(res, k)
			sub(k)
		}
	}
	emit("")
	for _, k := range fl {
		if backbone[k] {
			res = append(res, k)
			emit(k)
		}
	}
	return res
}

// stableKeys returns the keys of seq that base also has and that seq did
// not move: a longest run of them still in base order.
func stableKeys(seq []string, basePos map[string]int) map[string]bool {
	var keys []string
	for _, k := range seq {
		if _, ok := basePos[k]; ok {
			keys = append(keys, k)
		}
	}
	// Longest increasing subsequence by base position, O(n log n).
	tails := []int{}               // index into keys of the last element of a run of each length
	prev := make([]int, len(keys)) // predecessor in the run
	for i, k := range keys {
		p := basePos[k]
		lo, hi := 0, len(tails)
		for lo < hi {
			mid := (lo + hi) / 2
			if basePos[keys[tails[mid]]] < p {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		prev[i] = -1
		if lo > 0 {
			prev[i] = tails[lo-1]
		}
		if lo == len(tails) {
			tails = append(tails, i)
		} else {
			tails[lo] = i
		}
	}
	out := map[string]bool{}
	if len(tails) > 0 {
		for i := tails[len(tails)-1]; i >= 0; i = prev[i] {
			out[keys[i]] = true
		}
	}
	return out
}

func equalOrder(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// render writes v in the style of like: the same indentation unit (tabs
// for documents, spaces for databases, none for compact files), with or
// without a final newline.
func render(v *value, like []byte) []byte {
	indent := ""
	if i := bytes.IndexByte(like, '\n'); i >= 0 {
		rest := like[i+1:]
		n := 0
		for n < len(rest) && (rest[n] == ' ' || rest[n] == '\t') {
			n++
		}
		indent = string(rest[:n])
	}
	out := v.render(indent)
	if bytes.HasSuffix(like, []byte("\n")) {
		out = append(out, '\n')
	}
	return out
}
