package store

import "sync/atomic"

// Counted wraps a Store and counts the requests made to it, which is what
// a sync costs on a real network.
type Counted struct {
	Store
	Gets, Puts, Hases, Lists, Deletes atomic.Int64
}

func (c *Counted) Get(key string) ([]byte, error) { c.Gets.Add(1); return c.Store.Get(key) }
func (c *Counted) Put(key string, data []byte) error {
	c.Puts.Add(1)
	return c.Store.Put(key, data)
}
func (c *Counted) Has(key string) (bool, error)         { c.Hases.Add(1); return c.Store.Has(key) }
func (c *Counted) List(prefix string) ([]string, error) { c.Lists.Add(1); return c.Store.List(prefix) }
func (c *Counted) Delete(key string) error              { c.Deletes.Add(1); return c.Store.Delete(key) }
