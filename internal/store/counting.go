package store

import (
	"context"
	"io"
	"strings"
	"sync"
)

// Counting wraps a Store for tests and counts its calls by method and key.
type Counting struct {
	Store
	mu    sync.Mutex
	calls map[string]int
}

// NewCounting counts the calls made to st.
func NewCounting(st Store) *Counting { return &Counting{Store: st, calls: map[string]int{}} }

func (c *Counting) count(method, key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls[method+" "+key]++
}

// Calls is how many calls matched method and, when prefix isn't empty,
// started with it, such as Calls("Get", "analysis/").
func (c *Counting) Calls(method, prefix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for k, v := range c.calls {
		m, key, _ := strings.Cut(k, " ")
		if m == method && strings.HasPrefix(key, prefix) {
			n += v
		}
	}
	return n
}

// Reset forgets the calls counted so far.
func (c *Counting) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = map[string]int{}
}

func (c *Counting) PutIfAbsent(ctx context.Context, key string, r io.Reader) error {
	c.count("PutIfAbsent", key)
	return c.Store.PutIfAbsent(ctx, key, r)
}

func (c *Counting) Put(ctx context.Context, key string, r io.Reader) error {
	c.count("Put", key)
	return c.Store.Put(ctx, key, r)
}

func (c *Counting) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	c.count("Get", key)
	return c.Store.Get(ctx, key)
}

func (c *Counting) List(ctx context.Context, prefix string) ([]string, error) {
	c.count("List", prefix)
	return c.Store.List(ctx, prefix)
}

func (c *Counting) Head(ctx context.Context, key string) (Info, error) {
	c.count("Head", key)
	return c.Store.Head(ctx, key)
}

func (c *Counting) Delete(ctx context.Context, key string) error {
	c.count("Delete", key)
	return c.Store.Delete(ctx, key)
}
