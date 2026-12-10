// Package live keeps a device in sync continuously: it syncs when local
// files change, when another device announces news over the relay, and on a
// slow timer as a safety net.
package live

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/bytemain/weave/core"
	"github.com/bytemain/weave/relay"
)

type Options struct {
	Poll     time.Duration // how often to look for local changes (default 300ms)
	Fallback time.Duration // sync at least this often (default 30s)
	// OnSync is called after every sync that did something, or failed.
	OnSync func(*core.Result, error)
}

// Run blocks until ctx ends. Relay may be nil: the device then relies on the
// timer to learn about other devices.
func Run(ctx context.Context, d *core.Device, r *relay.Client, o Options) {
	if o.Poll == 0 {
		o.Poll = 300 * time.Millisecond
	}
	if o.Fallback == 0 {
		o.Fallback = 30 * time.Second
	}
	var news <-chan []byte
	if r != nil {
		news = r.Subscribe(ctx)
	}
	var seen map[string]core.Stat
	sync := func() {
		before := d.Head()
		res, err := d.Sync()
		if errors.Is(err, core.ErrWorktreeChanged) {
			seen = nil // files moved under us: look again on the next tick
			return
		}
		if err == nil {
			seen, _ = d.WT.List()
		}
		changed := err == nil && res.Head != before
		if (err != nil || changed) && o.OnSync != nil {
			o.OnSync(res, err)
		}
		if changed && r != nil {
			r.Publish(ctx, []byte(d.ID+" "+string(res.Head)))
		}
	}
	sync()
	poll := time.NewTicker(o.Poll)
	defer poll.Stop()
	fallback := time.NewTicker(o.Fallback)
	defer fallback.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-news:
			if !ok {
				news = nil
				continue
			}
			// Our own announcement comes back too; it needs no sync.
			if msg != nil && string(msg) == d.ID+" "+string(d.Head()) {
				continue
			}
			sync()
		case <-fallback.C:
			sync()
		case <-poll.C:
			cur, err := d.WT.List()
			if err == nil && !reflect.DeepEqual(cur, seen) {
				sync()
			}
		}
	}
}
