package symerge

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeJSONRealAttributeViews(t *testing.T) {
	paths, _ := filepath.Glob("testdata/av/*.json")
	if len(paths) == 0 {
		t.Fatal("no fixtures")
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		v, err := parse(data)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if got := render(v, data); !bytes.Equal(got, data) {
			t.Fatalf("%s: parse/render changed the file (%d -> %d bytes)", p, len(data), len(got))
		}
		if got, lossy, ok := MergeJSON(data, data, data); !ok || lossy || !bytes.Equal(got, data) {
			t.Fatalf("%s: self-merge changed the file", p)
		}
	}
}

const avBase = `{"id":"av1","name":"Tasks","keyValues":[` +
	`{"key":{"id":"k1","name":"Title","type":"block"},"values":[{"id":"v1","keyID":"k1","blockID":"r1","block":{"content":"one"}},{"id":"v2","keyID":"k1","blockID":"r2","block":{"content":"two"}}]},` +
	`{"key":{"id":"k2","name":"Status","type":"select"},"values":[{"id":"v3","keyID":"k2","blockID":"r1","mSelect":[{"content":"todo"}]}]}],` +
	`"keyIDs":["k1","k2"],"views":[{"id":"view1","name":"Table","itemIds":["r1","r2"]}]}`

func rep(s string, pairs ...string) []byte { return []byte(strings.NewReplacer(pairs...).Replace(s)) }

func TestMergeJSONRowsAndCells(t *testing.T) {
	// first: edits a cell of row 1 and renames a column.
	first := rep(avBase, `"content":"todo"`, `"content":"done"`, `"name":"Status"`, `"name":"State"`)
	// second: adds row 3, with its title cell, and a new column.
	second := rep(avBase,
		`{"id":"v2","keyID":"k1","blockID":"r2","block":{"content":"two"}}]`,
		`{"id":"v2","keyID":"k1","blockID":"r2","block":{"content":"two"}},{"id":"v9","keyID":"k1","blockID":"r3","block":{"content":"three"}}]`,
		`"itemIds":["r1","r2"]`, `"itemIds":["r1","r2","r3"]`,
		`"keyIDs":["k1","k2"]`, `"keyIDs":["k1","k2","k3"]`,
		`"mSelect":[{"content":"todo"}]}]}]`, `"mSelect":[{"content":"todo"}]}]},{"key":{"id":"k3","name":"Due","type":"date"}}]`)
	got, lossy, ok := MergeJSON([]byte(avBase), first, second)
	if !ok || lossy {
		t.Fatalf("ok=%v lossy=%v", ok, lossy)
	}
	for _, want := range []string{`"content":"done"`, `"name":"State"`, `"blockID":"r3"`, `"itemIds":["r1","r2","r3"]`,
		`"keyIDs":["k1","k2","k3"]`, `"name":"Due"`} {
		if !strings.Contains(string(got), want) {
			t.Fatalf("merged view lacks %s:\n%s", want, got)
		}
	}
	// Same result whichever side is first, since nothing collided.
	again, _, _ := MergeJSON([]byte(avBase), second, first)
	if string(again) != string(got) {
		t.Fatalf("order of sides changed a clean merge:\n%s\n%s", got, again)
	}
}

func TestMergeJSONDeleteRowVersusEdit(t *testing.T) {
	delRow2 := rep(avBase, `,{"id":"v2","keyID":"k1","blockID":"r2","block":{"content":"two"}}`, ``, `"itemIds":["r1","r2"]`, `"itemIds":["r1"]`)
	editRow2 := rep(avBase, `"content":"two"`, `"content":"TWO"`)
	// Row deleted here, untouched there: gone.
	got, lossy, ok := MergeJSON([]byte(avBase), delRow2, rep(avBase, `"name":"Tasks"`, `"name":"Work"`))
	if !ok || lossy || strings.Contains(string(got), `"v2"`) || !strings.Contains(string(got), `"name":"Work"`) {
		t.Fatalf("ok=%v lossy=%v got %s", ok, lossy, got)
	}
	// Row deleted here, edited there: the edit survives.
	got, _, ok = MergeJSON([]byte(avBase), delRow2, editRow2)
	if !ok || !strings.Contains(string(got), `"content":"TWO"`) {
		t.Fatalf("edit lost: %s", got)
	}
}

func TestMergeJSONSameCellIsLossy(t *testing.T) {
	a := rep(avBase, `"content":"todo"`, `"content":"done"`)
	b := rep(avBase, `"content":"todo"`, `"content":"blocked"`)
	got, lossy, ok := MergeJSON([]byte(avBase), a, b)
	if !ok || !lossy || !strings.Contains(string(got), `"content":"done"`) {
		t.Fatalf("ok=%v lossy=%v got %s", ok, lossy, got)
	}
}
