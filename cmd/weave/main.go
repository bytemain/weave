// Command weave syncs a directory with a remote store.
//
//	weave sync -data DIR -state DIR -remote DIR -device ID
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/bytemain/weave/core"
	"github.com/bytemain/weave/store"
	"github.com/bytemain/weave/symerge"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "sync" {
		fmt.Fprintln(os.Stderr, "usage: weave sync -data DIR -state DIR -remote DIR -device ID")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	data := fs.String("data", "", "directory to sync")
	state := fs.String("state", "", "directory for this device's local state (outside -data)")
	remote := fs.String("remote", "", "remote store directory")
	device := fs.String("device", "", "this device's ID")
	fs.Parse(os.Args[2:])
	if *data == "" || *state == "" || *remote == "" || *device == "" {
		fs.Usage()
		os.Exit(2)
	}
	wt := &core.DirWorktree{Root: *data, Ignore: func(p string) bool {
		return strings.HasPrefix(p, ".siyuan/") && strings.HasSuffix(p, ".lock")
	}}
	d, err := core.NewDevice(*device, store.NewDir(*state), store.NewDir(*remote), wt)
	if err != nil {
		fatal(err)
	}
	d.Mergers = core.Mergers{
		Docs:    map[string]core.DocMerger{".sy": symerge.Docs{}},
		Content: map[string]core.ContentMerger{".sy": symerge.Merge},
	}
	r, err := d.Sync()
	if err != nil {
		fatal(err)
	}
	fmt.Printf("head %s  committed=%v merged=%d changed=%d set-aside=%d\n",
		r.Head[:12], r.Committed, r.Merged, r.Changed, len(r.Losers))
	for _, l := range r.Losers {
		fmt.Printf("  set aside: %s (version %.12s)\n", l.Path, l.Hash)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "weave:", err)
	os.Exit(1)
}
