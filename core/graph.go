package core

import "sort"

// ancestors returns every commit reachable from h, including h.
func (o Objects) ancestors(h Hash) (map[Hash]*Commit, error) {
	seen := map[Hash]*Commit{}
	stack := []Hash{h}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == "" || seen[cur] != nil {
			continue
		}
		c, err := o.GetCommit(cur)
		if err != nil {
			return nil, err
		}
		seen[cur] = c
		stack = append(stack, c.Parents...)
	}
	return seen, nil
}

// IsAncestor reports whether a is b or one of b's ancestors.
func (o Objects) IsAncestor(a, b Hash) (bool, error) {
	if a == b {
		return true, nil
	}
	ac, err := o.GetCommit(a)
	if err != nil {
		return false, err
	}
	seen := map[Hash]bool{}
	stack := []Hash{b}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == a {
			return true, nil
		}
		if seen[cur] {
			continue
		}
		seen[cur] = true
		c, err := o.GetCommit(cur)
		if err != nil {
			return false, err
		}
		if c.Gen <= ac.Gen { // an ancestor always has a smaller generation
			continue
		}
		stack = append(stack, c.Parents...)
	}
	return false, nil
}

// MergeBases returns the common ancestors of a and b that are not ancestors
// of another common ancestor, sorted by hash.
func (o Objects) MergeBases(a, b Hash) ([]Hash, error) {
	aa, err := o.ancestors(a)
	if err != nil {
		return nil, err
	}
	bb, err := o.ancestors(b)
	if err != nil {
		return nil, err
	}
	common := map[Hash]*Commit{}
	for h, c := range aa {
		if bb[h] != nil {
			common[h] = c
		}
	}
	// A common ancestor reachable from another common ancestor is not a base.
	shadowed := map[Hash]bool{}
	var mark func(h Hash)
	mark = func(h Hash) {
		if shadowed[h] {
			return
		}
		shadowed[h] = true
		for _, p := range common[h].Parents {
			mark(p)
		}
	}
	for _, c := range common {
		for _, p := range c.Parents {
			mark(p)
		}
	}
	var bases []Hash
	for h := range common {
		if !shadowed[h] {
			bases = append(bases, h)
		}
	}
	sort.Slice(bases, func(i, j int) bool { return bases[i] < bases[j] })
	return bases, nil
}
