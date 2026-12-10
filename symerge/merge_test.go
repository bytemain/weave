package symerge

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtures(t *testing.T) map[string][]byte {
	paths, _ := filepath.Glob("testdata/*.sy")
	if len(paths) == 0 {
		t.Fatal("no fixtures")
	}
	out := map[string][]byte{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[p] = data
	}
	return out
}

// Reading a real document and writing it back must not change a byte, and
// merging a document with itself must return it unchanged.
func TestRoundTripRealDocuments(t *testing.T) {
	blocks := 0
	for p, data := range fixtures(t) {
		v, err := parse(data)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if got := render(v, data); !bytes.Equal(got, data) {
			t.Fatalf("%s: parse/render changed the document (%d -> %d bytes)", p, len(data), len(got))
		}
		d, err := extract(data)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		blocks += len(d.blocks)
		got, lossy, ok := Merge(data, data, data)
		if !ok || lossy || !bytes.Equal(got, data) {
			t.Fatalf("%s: self-merge ok=%v lossy=%v equal=%v", p, ok, lossy, bytes.Equal(got, data))
		}
	}
	t.Logf("%d blocks in fixtures", blocks)
}

// doc builds a small document: each line is "id" or "id:text", indentation
// (two spaces) nests under the previous shallower block.
func mk(lines ...string) []byte {
	type n struct {
		id, text string
		kids     []*n
	}
	root := &n{id: "root"}
	stack := []*n{root}
	for _, l := range lines {
		depth := 0
		for strings.HasPrefix(l, "  ") {
			l = l[2:]
			depth++
		}
		id, text, _ := strings.Cut(l, ":")
		node := &n{id: id, text: text}
		stack = stack[:depth+1]
		stack[depth].kids = append(stack[depth].kids, node)
		stack = append(stack, node)
	}
	var w func(x *n) string
	w = func(x *n) string {
		s := `{"ID":"` + x.id + `","Type":"NodeX","Properties":{"id":"` + x.id + `"}`
		var kids []string
		if x.text != "" {
			kids = append(kids, `{"Type":"NodeText","Data":"`+x.text+`"}`)
		}
		for _, k := range x.kids {
			kids = append(kids, w(k))
		}
		if len(kids) > 0 {
			s += `,"Children":[` + strings.Join(kids, ",") + `]`
		}
		return s + "}"
	}
	return []byte(w(root))
}

func check(t *testing.T, base, a, b []byte, wantLossy bool, want []byte) {
	t.Helper()
	got, lossy, ok := Merge(base, a, b)
	if !ok {
		t.Fatal("merge refused")
	}
	if string(got) != string(want) {
		t.Fatalf("merged:\n%s\nwant:\n%s", got, want)
	}
	if lossy != wantLossy {
		t.Fatalf("lossy = %v, want %v", lossy, wantLossy)
	}
}

func TestEditsToDifferentBlocks(t *testing.T) {
	base := mk("a:one", "b:two", "c:three")
	check(t, base, mk("a:ONE", "b:two", "c:three"), mk("a:one", "b:two", "c:THREE"), false,
		mk("a:ONE", "b:two", "c:THREE"))
}

func TestInsertsOnBothSides(t *testing.T) {
	base := mk("a:one", "b:two")
	check(t, base, mk("x:new", "a:one", "b:two"), mk("a:one", "b:two", "y:new"), false,
		mk("x:new", "a:one", "b:two", "y:new"))
	// Same position: both kept, first's insert first.
	check(t, base, mk("a:one", "x:new", "b:two"), mk("a:one", "y:new", "b:two"), false,
		mk("a:one", "x:new", "y:new", "b:two"))
}

func TestDeleteVersusEdit(t *testing.T) {
	base := mk("a:one", "b:two", "c:three")
	// Deleted on one side, untouched on the other: gone.
	check(t, base, mk("a:one", "c:three"), mk("a:one", "b:two", "c:THREE"), false, mk("a:one", "c:THREE"))
	// Deleted on one side, edited on the other: the edit survives.
	check(t, base, mk("a:one", "c:three"), mk("a:one", "b:TWO", "c:three"), false, mk("a:one", "b:TWO", "c:three"))
	// A deleted container survives when the other side added inside it.
	base = mk("l", "  i:item", "z:end")
	check(t, base, mk("z:end"), mk("l", "  i:item", "  j:more", "z:end"), false, mk("l", "  j:more", "z:end"))
}

func TestMoveAndEdit(t *testing.T) {
	base := mk("a:one", "l", "  i:item", "b:two")
	// One side moves b into the list, the other edits b: moved and edited.
	check(t, base, mk("a:one", "l", "  i:item", "  b:two"), mk("a:one", "l", "  i:item", "b:TWO"), false,
		mk("a:one", "l", "  i:item", "  b:TWO"))
	// Reorder on one side, edit on the other.
	base = mk("a:one", "b:two", "c:three")
	check(t, base, mk("c:three", "a:one", "b:two"), mk("a:one", "b:TWO", "c:three"), false,
		mk("c:three", "a:one", "b:TWO"))
	check(t, base, mk("a:one", "b:TWO", "c:three"), mk("c:three", "a:one", "b:two"), false,
		mk("c:three", "a:one", "b:TWO"))
}

func TestSameBlockEditedTwiceIsLossy(t *testing.T) {
	base := mk("a:one", "b:two")
	check(t, base, mk("a:FIRST", "b:two"), mk("a:SECOND", "b:TWO"), true, mk("a:FIRST", "b:TWO"))
}

func TestConcurrentMovesCannotLoop(t *testing.T) {
	base := mk("p", "  x:px", "q", "  y:qy")
	a := mk("q", "  y:qy", "  p", "    x:px") // p under q
	b := mk("p", "  x:px", "  q", "    y:qy") // q under p
	got, lossy, ok := Merge(base, a, b)
	if !ok || !lossy {
		t.Fatalf("ok=%v lossy=%v", ok, lossy)
	}
	d, err := extract(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p", "q", "x", "y"} {
		if d.blocks[id] == nil {
			t.Fatalf("block %s lost in %s", id, got)
		}
	}
}

func TestPropertiesMergeByKey(t *testing.T) {
	base := []byte(`{"ID":"root","Properties":{"id":"root","updated":"20260101000000"},"Children":[{"ID":"a","Properties":{"id":"a","updated":"20260101000000"},"Children":[{"Type":"NodeText","Data":"x"}]}]}`)
	a := []byte(`{"ID":"root","Properties":{"id":"root","updated":"20260102000000"},"Children":[{"ID":"a","Properties":{"id":"a","updated":"20260102000000","bookmark":"k"},"Children":[{"Type":"NodeText","Data":"x"}]}]}`)
	b := []byte(`{"ID":"root","Properties":{"id":"root","updated":"20260103000000"},"Children":[{"ID":"a","Properties":{"id":"a","updated":"20260103000000"},"Children":[{"Type":"NodeText","Data":"y"}]}]}`)
	want := []byte(`{"ID":"root","Properties":{"id":"root","updated":"20260103000000"},"Children":[{"ID":"a","Properties":{"id":"a","updated":"20260103000000","bookmark":"k"},"Children":[{"Type":"NodeText","Data":"y"}]}]}`)
	check(t, base, a, b, false, want)
	check(t, base, b, a, false, want)
}
