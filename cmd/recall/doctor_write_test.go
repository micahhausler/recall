package main

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/aws/smithy-go"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/store"
)

const doctorS3TOML = "host = \"laptop-a\"\n[store]\nkind = \"s3\"\n[store.s3]\nbucket = \"chat-archive-123456789012-us-west-2-an\"\nregion = \"us-west-2\"\n"

// recordingStore logs the calls a fake s3 store takes, and refuses the
// ones deny names with AccessDenied.
type recordingStore struct {
	*store.Mem
	log  *[]string
	deny func(op, key string) bool
	// creds fails the credential check, before any call.
	creds error
}

func (r recordingStore) CheckCredentials(context.Context) error { return r.creds }

// denyMessage is the message a refusal carries; tests plant an ARN in it.
var denyMessage = "Access Denied"

// recordMu guards the logs fakes append to from the observe's workers.
var recordMu sync.Mutex

func (r recordingStore) do(op, key string) error {
	recordMu.Lock()
	*r.log = append(*r.log, op+" "+key)
	recordMu.Unlock()
	if r.deny != nil && r.deny(op, key) {
		return &smithy.GenericAPIError{Code: "AccessDenied", Message: denyMessage}
	}
	return nil
}

func (r recordingStore) PutIfAbsent(ctx context.Context, key string, rd io.Reader) error {
	if err := r.do("PutIfAbsent", key); err != nil {
		return err
	}
	return r.Mem.PutIfAbsent(ctx, key, rd)
}

func (r recordingStore) Put(ctx context.Context, key string, rd io.Reader) error {
	if err := r.do("Put", key); err != nil {
		return err
	}
	return r.Mem.Put(ctx, key, rd)
}

func (r recordingStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := r.do("Get", key); err != nil {
		return nil, err
	}
	return r.Mem.Get(ctx, key)
}

func (r recordingStore) List(ctx context.Context, prefix string) ([]string, error) {
	if err := r.do("List", prefix); err != nil {
		return nil, err
	}
	return r.Mem.List(ctx, prefix)
}

func (r recordingStore) Head(ctx context.Context, key string) (store.Info, error) {
	if err := r.do("Head", key); err != nil {
		return store.Info{}, err
	}
	return r.Mem.Head(ctx, key)
}

func (r recordingStore) Delete(ctx context.Context, key string) error {
	if err := r.do("Delete", key); err != nil {
		return err
	}
	return r.Mem.Delete(ctx, key)
}

// Doctor asks before the bucket write check, --yes runs it, --dry-run and
// no terminal don't, and a refusal is a finding naming the grant.
func TestDoctorBucketWriteCheck(t *testing.T) {
	f := newDoctorFixture(t, doctorS3TOML)
	var log []string
	rs := recordingStore{Mem: store.NewMem(), log: &log}
	f.deps.openStore = func(context.Context, *archiveEnv) (store.Store, error) { return rs, nil }
	writes := func() string {
		var out []string
		for _, l := range log {
			if strings.HasSuffix(l, "learn/write-check/laptop-a") {
				out = append(out, l)
			}
		}
		log = nil
		return strings.Join(out, ", ")
	}

	for name, o := range map[string]doctorOpts{"dry-run": {dryRun: true}, "no terminal": {}} {
		code, out := f.run(t, o)
		if code != 0 || writes() != "" || !strings.Contains(out, "- bucket write: not checked") {
			t.Errorf("%s: exit %d, wrote:\n%s", name, code, out)
		}
	}
	if code, out := f.runWith(t, doctorOpts{}, "n\r"); code != 0 || writes() != "" ||
		!strings.Contains(out, "Write and delete s3://chat-archive-123456789012-us-west-2-an/learn/write-check/laptop-a to check the run profile can write? [Y/n]") {
		t.Errorf("a no: exit %d, wrote:\n%s", code, out)
	}
	if code, out := f.runWith(t, doctorOpts{}, "\r"); code != 0 || writes() != "Put learn/write-check/laptop-a, Delete learn/write-check/laptop-a" {
		t.Errorf("a yes: exit %d:\n%s", code, out)
	}
	code, out := f.run(t, doctorOpts{yes: true})
	if code != 0 || writes() != "Put learn/write-check/laptop-a, Delete learn/write-check/laptop-a" || !strings.Contains(out, "nothing to fix") {
		t.Errorf("--yes: exit %d:\n%s", code, out)
	}

	rs.deny = func(op, key string) bool { return op == "Put" }
	f.deps.openStore = func(context.Context, *archiveEnv) (store.Store, error) { return rs, nil }
	code, out = f.run(t, doctorOpts{yes: true})
	wantIn(t, out, "- bucket write: writing learn/write-check/laptop-a was refused; the run profile needs s3:PutObject on arn:aws:s3:::chat-archive-123456789012-us-west-2-an/learn/write-check/*",
		"fix: grant it to the run profile (docs/store.md has the run policy)")
	if code != 1 {
		t.Errorf("a refused write exited %d", code)
	}
}

func TestDoctorPinsAllDigitHost(t *testing.T) {
	f := newDoctorFixture(t, "")
	f.deps.goos, f.deps.hostname = "darwin", "12345"
	if code, out := f.run(t, doctorOpts{yes: true}); code != 0 {
		t.Fatalf("--yes = %d:\n%s", code, out)
	}
	c, err := config.Load(f.base)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := c.Settings(f.home, ""); err != nil || s.Host != "12345" {
		t.Errorf("host = %v, %v", s, err)
	}
}
