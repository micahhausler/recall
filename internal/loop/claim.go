package loop

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/store"
)

// ReadClaim reads the host that claimed the reduce on this store, or ""
// when none has.
func ReadClaim(ctx context.Context, st store.Store) (string, error) {
	claim, err := readKey(ctx, st, store.ReducerKey)
	if err != nil || claim != "" {
		return claim, err
	}
	claim, err = readKey(ctx, st, store.ProposerKey)
	if archive.IsDenied(err) {
		return "", nil
	}
	return claim, err
}

func readKey(ctx context.Context, st store.Store, key string) (string, error) {
	r, err := st.Get(ctx, key)
	if errors.Is(err, store.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, 1024))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// TakeClaim records host as the store's reducer. The store writes only
// absent keys, so the first claim wins and a later one changes nothing:
// it returns nil, and the caller reads the claim to learn who holds it.
func TakeClaim(ctx context.Context, st store.Store, host string) error {
	err := st.PutIfAbsent(ctx, store.ReducerKey, strings.NewReader(host+"\n"))
	if errors.Is(err, store.ErrExists) {
		return nil
	}
	if err != nil {
		return err
	}
	return passDenied(st.PutIfAbsent(ctx, store.ProposerKey, strings.NewReader(host+"\n")))
}

// MoveClaim overwrites the claim with host, the new name first, so a
// failure between the writes leaves the claim where it was.
func MoveClaim(ctx context.Context, st store.Store, host string) error {
	if err := passDenied(st.Put(ctx, store.ProposerKey, strings.NewReader(host+"\n"))); err != nil {
		return err
	}
	return st.Put(ctx, store.ReducerKey, strings.NewReader(host+"\n"))
}

// passDenied drops a refused write of ProposerKey, which a run policy from
// an older release doesn't grant.
func passDenied(err error) error {
	if archive.IsDenied(err) || errors.Is(err, store.ErrExists) {
		return nil
	}
	return err
}
