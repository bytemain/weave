// Command weave syncs a directory with a remote store.
//
//	weave sync  -data DIR -state DIR -remote DIR -device ID
//	weave watch -data DIR -state DIR -remote DIR -device ID [-relay URL -topic T]
//	weave relay -addr :8787
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"

	"github.com/bytemain/weave/core"
	"github.com/bytemain/weave/live"
	"github.com/bytemain/weave/relay"
	"github.com/bytemain/weave/store"
	"github.com/bytemain/weave/symerge"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "relay":
		fs := flag.NewFlagSet("relay", flag.ExitOnError)
		addr := fs.String("addr", ":8787", "listen address")
		fs.Parse(os.Args[2:])
		fmt.Println("relay listening on", *addr)
		fatal(http.ListenAndServe(*addr, relay.NewServer()))
	case "sync", "watch":
		fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
		data := fs.String("data", "", "directory to sync")
		state := fs.String("state", "", "directory for this device's local state (outside -data)")
		remote := fs.String("remote", "", "remote store directory")
		device := fs.String("device", "", "this device's ID")
		relayURL := fs.String("relay", "", "watch: relay URL for live sync (optional)")
		topic := fs.String("topic", "default", "watch: relay topic shared by the devices of one repository")
		fs.Parse(os.Args[2:])
		if *data == "" || *state == "" || *remote == "" || *device == "" {
			fs.Usage()
			os.Exit(2)
		}
		wt := &core.DirWorktree{Root: *data, Ignore: func(p string) bool {
			return strings.HasPrefix(p, ".siyuan/") && strings.HasSuffix(p, ".lock")
		}}
		// With WEAVE_PASSPHRASE set, everything sent to the remote is
		// encrypted on this device first.
		counted := &store.Counted{Store: store.NewDir(*remote)}
		var rs store.Store = counted
		if pass := os.Getenv("WEAVE_PASSPHRASE"); pass != "" {
			sealed, err := store.OpenSealed(rs, pass)
			if err != nil {
				fatal(err)
			}
			rs = sealed
		}
		d, err := core.NewDevice(*device, store.NewDir(*state), rs, wt)
		if err != nil {
			fatal(err)
		}
		d.Mergers = core.Mergers{
			Docs:    map[string]core.DocMerger{".sy": symerge.Docs{}},
			Content: map[string]core.ContentMerger{".sy": symerge.Merge, ".json": symerge.MergeJSON},
		}
		if os.Args[1] == "sync" {
			r, err := d.Sync()
			if err != nil {
				fatal(err)
			}
			report(r)
			if os.Getenv("WEAVE_STATS") != "" {
				fmt.Fprintf(os.Stderr, "remote requests: get=%d put=%d has=%d list=%d\n",
					counted.Gets.Load(), counted.Puts.Load(), counted.Hases.Load(), counted.Lists.Load())
			}
			return
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		var rc *relay.Client
		if *relayURL != "" {
			rc = &relay.Client{URL: strings.TrimRight(*relayURL, "/"), Topic: *topic}
		}
		live.Run(ctx, d, rc, live.Options{OnSync: func(r *core.Result, err error) {
			if err != nil {
				fmt.Fprintln(os.Stderr, "weave:", err)
				return
			}
			report(r)
		}})
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: weave sync|watch -data DIR -state DIR -remote DIR -device ID [-relay URL -topic T]\n       weave relay -addr :8787")
	os.Exit(2)
}

func report(r *core.Result) {
	if r.Head == "" {
		fmt.Println("nothing to sync yet")
		return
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
