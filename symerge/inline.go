package symerge

import (
	"encoding/json"
	"unicode/utf8"
)

// Inline content (the text of a paragraph) is merged as a sequence of
// tokens: every character of a plain text node is one token, every other
// inline node (a link, a styled span, an image) is one token. Two edits to
// different parts of the same paragraph both survive.

type token struct {
	text bool
	s    string // the character, or the node's compact JSON
}

func plainText(v *value) (string, bool) {
	if v.kind != 'o' || len(v.keys) != 2 || v.keys[0] != "Type" || v.keys[1] != "Data" {
		return "", false
	}
	if t, _ := v.vals[0].str(); t != "NodeText" {
		return "", false
	}
	return v.vals[1].str()
}

func tokenize(nodes []json.RawMessage) ([]token, bool) {
	var out []token
	for _, raw := range nodes {
		v, err := parse(raw)
		if err != nil {
			return nil, false
		}
		if s, ok := plainText(v); ok {
			for len(s) > 0 {
				_, n := utf8.DecodeRuneInString(s)
				out = append(out, token{true, s[:n]})
				s = s[n:]
			}
			continue
		}
		out = append(out, token{false, v.String()})
	}
	return out, true
}

func untokenize(toks []token) []json.RawMessage {
	var out []json.RawMessage
	text := ""
	flush := func() {
		if text == "" {
			return
		}
		data, _ := marshalNoEscape(text)
		out = append(out, json.RawMessage(`{"Type":"NodeText","Data":`+string(data)+`}`))
		text = ""
	}
	for _, t := range toks {
		if t.text {
			text += t.s
			continue
		}
		flush()
		out = append(out, json.RawMessage(t.s))
	}
	flush()
	return out
}

// lcsMatch returns, for each index of a, the index of b it is matched to in
// a longest common subsequence, or -1.
func lcsMatch(a, b []token) []int {
	n, m := len(a), len(b)
	dp := make([][]int32, n+1)
	for i := range dp {
		dp[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	match := make([]int, n)
	i, j := 0, 0
	for i < n {
		switch {
		case j < m && a[i] == b[j]:
			match[i] = j
			i++
			j++
		case j < m && dp[i][j+1] > dp[i+1][j]:
			j++
		default:
			match[i] = -1
			i++
		}
	}
	return match
}

const maxInlineCells = 4 << 20 // above this the table is not worth building

// mergeInline merges first and second, both derived from anc. Where both
// changed the same stretch, first's version is kept and conflict is true.
// ok is false when the content cannot be tokenized or is too large.
func mergeInline(anc, first, second []json.RawMessage) (out []json.RawMessage, conflict, ok bool) {
	o, ok1 := tokenize(anc)
	a, ok2 := tokenize(first)
	b, ok3 := tokenize(second)
	if !ok1 || !ok2 || !ok3 || len(o)*len(a) > maxInlineCells || len(o)*len(b) > maxInlineCells {
		return nil, false, false
	}
	ma, mb := lcsMatch(o, a), lcsMatch(o, b)
	var res []token
	same := func(x, y []token) bool {
		if len(x) != len(y) {
			return false
		}
		for i := range x {
			if x[i] != y[i] {
				return false
			}
		}
		return true
	}
	io, ia, ib := 0, 0, 0
	emit := func(eo, ea, eb int) { // merge the stretch before the next anchor
		so, sa, sb := o[io:eo], a[ia:ea], b[ib:eb]
		switch {
		case same(sa, sb), same(sb, so):
			res = append(res, sa...)
		case same(sa, so):
			res = append(res, sb...)
		default:
			conflict = true
			res = append(res, sa...)
		}
	}
	for k := range o {
		if ma[k] < 0 || mb[k] < 0 {
			continue
		}
		// o[k] survives on both sides: an anchor.
		emit(k, ma[k], mb[k])
		res = append(res, o[k])
		io, ia, ib = k+1, ma[k]+1, mb[k]+1
	}
	emit(len(o), len(a), len(b))
	return untokenize(res), conflict, true
}
