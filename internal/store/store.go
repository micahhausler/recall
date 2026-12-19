// Package store is where archives and later analysis live. A Store holds
// immutable objects under slash-separated keys; backends are registered by
// the name used in config ("fs", "s3"), so adding one is a new file, not a
// change to callers.
//
// Pending keeps observe's analysis/ writes on disk until Upload.
package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/micahhausler/recall/internal/config"
)

// ReducerKey is the store object that records the one host that runs the
// reduce on that store, so two machines sharing it don't both propose.
// Every release so far writes it, so it holds the claim while
// ProposerKey, its new name, is written beside it.
const ReducerKey = "learn/reducer"

// ProposerKey is ReducerKey's new name; read when ReducerKey is absent.
const ProposerKey = "learn/proposer"

// ErrExists is returned by PutIfAbsent when the key already holds an object.
var ErrExists = errors.New("object already exists")

// ErrNotExist is returned by Get and Head for a missing key.
var ErrNotExist = errors.New("object does not exist")

// sizer is a Get body that knows its object's size.
type sizer interface{ Size() int64 }

// Info describes a stored object.
type Info struct {
	Size int64
}

// Store holds immutable objects: an upload never overwrites.
type Store interface {
	// PutIfAbsent writes an object only if the key is empty; ErrExists otherwise.
	PutIfAbsent(ctx context.Context, key string, r io.Reader) error
	// Put writes an object, replacing any existing one. The reducer claim
	// handoff (`recall init --claim`) is its only caller; archives
	// and ledger versions go through PutIfAbsent and are never overwritten.
	Put(ctx context.Context, key string, r io.Reader) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// List returns every key under the prefix, sorted.
	List(ctx context.Context, prefix string) ([]string, error)
	Head(ctx context.Context, key string) (Info, error)
	// Delete removes the object at key; a missing key is no error, so a
	// repeated prune is safe. The reducer's host-review prune is its only
	// caller; archives and ledger versions are never deleted.
	Delete(ctx context.Context, key string) error
}

// Factory opens a backend from the merged store settings.
type Factory func(ctx context.Context, s config.StoreSettings) (Store, error)

var registry = map[string]Factory{}

// Register adds a backend under its config name.
func Register(kind string, f Factory) {
	registry[kind] = f
}

// Open opens the backend settings.Kind names.
func Open(ctx context.Context, s config.StoreSettings) (Store, error) {
	f, ok := registry[s.Kind]
	if !ok {
		return nil, fmt.Errorf("unknown store.kind %q; have %s", s.Kind, strings.Join(Kinds(), ", "))
	}
	return f(ctx, s)
}

// Kinds lists the registered backends' config names, sorted.
func Kinds() []string {
	kinds := make([]string, 0, len(registry))
	for k := range registry {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return kinds
}

// Mem is an in-memory Store for tests.
type Mem struct {
	mu      sync.Mutex
	objects map[string][]byte
}

// NewMem returns an empty in-memory store.
func NewMem() *Mem {
	return &Mem{objects: map[string][]byte{}}
}

func (m *Mem) PutIfAbsent(ctx context.Context, key string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.objects[key]; ok {
		return fmt.Errorf("%s: %w", key, ErrExists)
	}
	m.objects[key] = data
	return nil
}

func (m *Mem) Put(ctx context.Context, key string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = data
	return nil
}

func (m *Mem) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objects[key]
	if !ok {
		return nil, fmt.Errorf("%s: %w", key, ErrNotExist)
	}
	return sizedBody{io.NopCloser(strings.NewReader(string(data))), int64(len(data))}, nil
}

func (m *Mem) List(ctx context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []string
	for k := range m.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, nil
}

func (m *Mem) Delete(ctx context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
}

func (m *Mem) Head(ctx context.Context, key string) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objects[key]
	if !ok {
		return Info{}, fmt.Errorf("%s: %w", key, ErrNotExist)
	}
	return Info{Size: int64(len(data))}, nil
}
