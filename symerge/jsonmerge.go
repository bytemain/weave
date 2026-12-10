package symerge

// MergeJSON is a three-way merge for structured JSON files such as SiYuan's
// attribute views (databases). Objects merge key by key. Arrays whose items
// can be told apart (objects with an "id", or {"key":{"id":...}} pairs, or
// distinct strings) merge item by item, so a row added on one device and a
// cell edited on another both survive. Anything else is one unit: if both
// sides changed it, first wins and lossy is set.
func MergeJSON(base, first, second []byte) (merged []byte, lossy, ok bool) {
	var b *value
	var err error
	if base != nil {
		if b, err = parse(base); err != nil {
			return nil, false, false
		}
	}
	f, err := parse(first)
	if err != nil {
		return nil, false, false
	}
	s, err := parse(second)
	if err != nil {
		return nil, false, false
	}
	m := &jsonMerger{}
	return render(m.merge(b, f, s), first), m.lossy, true
}

type jsonMerger struct{ lossy bool }

func (m *jsonMerger) merge(b, f, s *value) *value {
	fs, ss := f.String(), s.String()
	if fs == ss {
		return f
	}
	if b != nil {
		switch b.String() {
		case fs:
			return s
		case ss:
			return f
		}
	}
	if f.kind == 'o' && s.kind == 'o' && (b == nil || b.kind == 'o') {
		return m.object(b, f, s)
	}
	if f.kind == 'a' && s.kind == 'a' && (b == nil || b.kind == 'a') {
		if out, ok := m.array(b, f, s); ok {
			return out
		}
	}
	m.lossy = true
	return f
}

func (m *jsonMerger) object(b, f, s *value) *value {
	out := &value{kind: 'o'}
	done := map[string]bool{}
	for _, k := range append(append([]string{}, f.keys...), s.keys...) {
		if done[k] {
			continue
		}
		done[k] = true
		bv, fv, sv := b.get(k), f.get(k), s.get(k)
		var res *value
		switch {
		case fv != nil && sv != nil:
			res = m.merge(bv, fv, sv)
		case fv != nil: // second has no such key: it removed it, or first added it
			if bv == nil || bv.String() != fv.String() {
				res = fv
			}
		default:
			if bv == nil || bv.String() != sv.String() {
				res = sv
			}
		}
		if res != nil {
			out.keys = append(out.keys, k)
			out.vals = append(out.vals, res)
		}
	}
	return out
}

// itemKey identifies an array item, or returns "" when it has no identity.
func itemKey(v *value) string {
	switch v.kind {
	case 'r':
		if _, ok := v.str(); ok {
			return "s:" + string(v.raw)
		}
	case 'o':
		if id, ok := v.get("id").str(); ok && id != "" {
			return "id:" + id
		}
		if id, ok := v.get("key").get("id").str(); ok && id != "" {
			return "key:" + id
		}
	}
	return ""
}

func keyed(v *value) ([]string, map[string]*value, bool) {
	if v == nil {
		return nil, map[string]*value{}, true
	}
	items := map[string]*value{}
	var order []string
	for _, it := range v.vals {
		k := itemKey(it)
		if k == "" || items[k] != nil {
			return nil, nil, false
		}
		items[k] = it
		order = append(order, k)
	}
	return order, items, true
}

func (m *jsonMerger) array(b, f, s *value) (*value, bool) {
	bo, bi, ok1 := keyed(b)
	fo, fi, ok2 := keyed(f)
	so, si, ok3 := keyed(s)
	if !ok1 || !ok2 || !ok3 {
		return nil, false
	}
	result := map[string]*value{}
	for _, k := range append(append(append([]string{}, bo...), fo...), so...) {
		if _, seen := result[k]; seen {
			continue
		}
		bv, fv, sv := bi[k], fi[k], si[k]
		var res *value
		switch {
		case fv != nil && sv != nil:
			res = m.merge(bv, fv, sv)
		case fv != nil: // removed by second unless first changed or added it
			if bv == nil || bv.String() != fv.String() {
				res = fv
			}
		case sv != nil:
			if bv == nil || bv.String() != sv.String() {
				res = sv
			}
		}
		result[k] = res // nil records "dropped"
	}
	alive := func(l []string) []string {
		var out []string
		for _, k := range l {
			if result[k] != nil {
				out = append(out, k)
			}
		}
		return out
	}
	out := &value{kind: 'a'}
	for _, k := range mergeOrder(alive(bo), alive(fo), alive(so), true, true) {
		out.vals = append(out.vals, result[k])
	}
	return out, true
}
