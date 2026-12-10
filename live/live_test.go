package live

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bytemain/weave/core"
	"github.com/bytemain/weave/relay"
	"github.com/bytemain/weave/store"
	"github.com/bytemain/weave/symerge"
)

// Two devices running live: an edit saved on one shows up on the other
// within a couple of seconds, with no timer involved, and edits to
// different blocks of the same document made at the same moment both land.
func TestEditsPropagateLive(t *testing.T) {
	srv := httptest.NewServer(relay.NewServer())
	defer srv.Close()
	remote := store.NewDir(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 2)
	var roots []string
	for i := 0; i < 2; i++ {
		root := t.TempDir()
		roots = append(roots, root)
		d, err := core.NewDevice(fmt.Sprintf("dev%d", i), store.NewDir(t.TempDir()), remote, &core.DirWorktree{Root: root})
		if err != nil {
			t.Fatal(err)
		}
		d.Mergers = core.Mergers{
			Docs:    map[string]core.DocMerger{".sy": symerge.Docs{}},
			Content: map[string]core.ContentMerger{".sy": symerge.Merge},
		}
		rc := &relay.Client{URL: srv.URL, Topic: "t"}
		go func() {
			Run(ctx, d, rc, Options{Poll: 50 * time.Millisecond, Fallback: time.Hour})
			done <- true
		}()
	}
	defer func() { cancel(); <-done; <-done }()

	doc := func(a, b string) string {
		return `{"ID":"root","Properties":{"id":"root"},"Children":[` +
			`{"ID":"a","Properties":{"id":"a"},"Children":[{"Type":"NodeText","Data":"` + a + `"}]},` +
			`{"ID":"b","Properties":{"id":"b"},"Children":[{"Type":"NodeText","Data":"` + b + `"}]}]}`
	}
	write := func(i int, s string) {
		tmp := filepath.Join(roots[i], ".weave-tmp-test")
		if err := os.WriteFile(tmp, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(roots[i], "doc.sy")); err != nil {
			t.Fatal(err)
		}
	}
	waitFor := func(i int, want string) time.Duration {
		t.Helper()
		start := time.Now()
		for time.Since(start) < 10*time.Second {
			if got, _ := os.ReadFile(filepath.Join(roots[i], "doc.sy")); string(got) == want {
				return time.Since(start)
			}
			time.Sleep(10 * time.Millisecond)
		}
		got, _ := os.ReadFile(filepath.Join(roots[i], "doc.sy"))
		t.Fatalf("dev%d never reached the expected document; has:\n%s", i, got)
		return 0
	}
	write(0, doc("1", "1"))
	t.Logf("first document reached the other device in %v", waitFor(1, doc("1", "1")))
	time.Sleep(2100 * time.Millisecond) // let mtimes age past the racy window

	// Same moment, different blocks.
	write(0, doc("A", "1"))
	write(1, doc("1", "B"))
	d0 := waitFor(0, doc("A", "B"))
	d1 := waitFor(1, doc("A", "B"))
	t.Logf("concurrent edits merged on both devices in %v / %v", d0, d1)
	if d0 > 5*time.Second || d1 > 5*time.Second {
		t.Fatalf("too slow for live sync: %v / %v", d0, d1)
	}
}
