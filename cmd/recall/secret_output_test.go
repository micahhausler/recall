package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/processcreds"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/store"
)

const fakeProcessSecret = "not-a-real-secret-value"

// processParseErr is a credential_process error whose malformed output
// holds a secret, from the SDK's own provider.
func processParseErr(t *testing.T) error {
	t.Helper()
	script := filepath.Join(t.TempDir(), "creds.sh")
	body := "#!/bin/sh\nprintf '{\"Version\": 1, \"SecretAccessKey\": \"" + fakeProcessSecret + "\",\\n\"SessionToken\": \"" + fakeProcessSecret + "\"'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := aws.NewCredentialsCache(processcreds.NewProvider(script)).Retrieve(context.Background())
	if err == nil || !strings.Contains(err.Error(), fakeProcessSecret) {
		t.Fatalf("the provider's error doesn't carry the output: %v", err)
	}
	return err
}

func noSecret(t *testing.T, where, out string) {
	t.Helper()
	if strings.Contains(out, fakeProcessSecret) {
		t.Errorf("%s printed the credential_process output:\n%s", where, out)
	}
	if !strings.Contains(out, "credentials didn't work") {
		t.Errorf("%s doesn't say the credentials didn't work:\n%s", where, out)
	}
}

// Init's account read prints no credential_process output.
func TestInitHidesProcessOutput(t *testing.T) {
	h := newS3Init(t, nil)
	h.account = ""
	h.credErr = processParseErr(t)
	_, out, errText := h.runInitCode(t, true, s3FirstKeys)
	noSecret(t, "init", out+errText)
	if !strings.Contains(out+errText, store.CredsFailed("recall-setup")) {
		t.Errorf("init doesn't name the profile:\n%s", out+errText)
	}
}

// Status prints no credential_process output, and keeps an ARN.
func TestStatusHidesProcessOutput(t *testing.T) {
	f := newStatusFixture(t, doctorS3TOML)
	perr := processParseErr(t)
	f.deps.openStore = func(context.Context, *archiveEnv) (store.Store, error) {
		return nil, fmt.Errorf("operation error S3: GetObject, get identity: get credentials: %w", perr)
	}
	f.deps.loadAWS = func(context.Context, config.S3Settings) (aws.Config, error) {
		return aws.Config{}, errors.New("failed to load profile: arn:aws:iam::123456789012:user/you")
	}
	out := f.run(t)
	noSecret(t, "status", out)
	if !strings.Contains(out, "arn:aws:iam::123456789012:user/you") {
		t.Errorf("status dropped an ARN:\n%s", out)
	}
}

// Doctor's write check prints no credential_process output, and keeps an ARN.
func TestDoctorHidesProcessOutput(t *testing.T) {
	f := newDoctorFixture(t, doctorS3TOML)
	perr := fmt.Errorf("operation error S3: PutObject, get identity: get credentials: %w", processParseErr(t))
	f.deps.openStore = func(context.Context, *archiveEnv) (store.Store, error) {
		return processFailStore{Mem: store.NewMem(), put: perr}, nil
	}
	_, out := f.run(t, doctorOpts{yes: true})
	noSecret(t, "doctor", out)
	f.deps.openStore = func(context.Context, *archiveEnv) (store.Store, error) {
		return processFailStore{Mem: store.NewMem(), put: errors.New("User: arn:aws:iam::123456789012:user/you is not authorized")}, nil
	}
	if _, out = f.run(t, doctorOpts{yes: true}); !strings.Contains(out, "arn:aws:iam::123456789012:user/you") {
		t.Errorf("doctor dropped an ARN:\n%s", out)
	}
}

// processFailStore fails Put with a set error.
type processFailStore struct {
	*store.Mem
	put error
}

func (s processFailStore) Put(ctx context.Context, key string, r io.Reader) error { return s.put }

// brokenS3 is an s3 store whose profile's credential_process prints a
// secret in malformed output, at an endpoint no request may reach.
func brokenS3(t *testing.T) string {
	t.Helper()
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "AWS_") {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "creds.sh")
	body := "#!/bin/sh\nprintf '{\"Version\": 1, \"SecretAccessKey\": \"" + fakeProcessSecret + "\",\\n\"SessionToken\": \"" + fakeProcessSecret + "\"'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "config")
	if err := os.WriteFile(cfg, []byte("[profile broken]\nregion = us-west-2\ncredential_process = "+script+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", cfg)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a request reached the server: %s %s", r.Method, r.URL.Path)
	}))
	t.Cleanup(server.Close)
	return "[store]\nkind = \"s3\"\n[store.s3]\nprofile = \"broken\"\nregion = \"us-west-2\"\nbucket = \"chat-archive-123456789012-us-west-2-an\"\nendpoint = \"" + server.URL + "\"\n"
}

// Sync, the archive, and the ledger sync print and write no
// credential_process output when every store call fails on it.
func TestSyncHidesProcessOutput(t *testing.T) {
	toml := brokenS3(t)
	newSyncStore(t)
	f := newSyncFixture(t, "", "laptop-a", toml)
	f.clk.T = monday
	f.transcript(t, "s1", monday.Add(-72*time.Hour))
	_, out, errOut := f.sync(t, true)
	all := out + errOut
	all += captureStderr(t, func() {
		all += captureStdout(t, func() {
			archiveRun(context.Background(), f.env, 4, false, false)
			learnRulesSync(context.Background(), f.env)
		})
	})
	if strings.Contains(all, fakeProcessSecret) {
		t.Errorf("printed the credential_process output:\n%s", all)
	}
	if !strings.Contains(all, store.CredsFailed("broken")) {
		t.Errorf("no step reached the store:\n%s", all)
	}
	filepath.Walk(f.home, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if data, _ := os.ReadFile(path); strings.Contains(string(data), fakeProcessSecret) {
			t.Errorf("%s holds the credential_process output", path)
		}
		return nil
	})
}

// A setup-profile credential failure whose output says NotFound and 403
// is neither a missing bucket nor a refusal: init names the profile,
// creates nothing, and asks for no grant.
func TestInitSetupCredsFailure(t *testing.T) {
	h := newS3Init(t, nil)
	script := filepath.Join(t.TempDir(), "creds.sh")
	body := "#!/bin/sh\nprintf 'NotFound StatusCode: 403 AccessDenied " + fakeProcessSecret + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	_, perr := aws.NewCredentialsCache(processcreds.NewProvider(script)).Retrieve(context.Background())
	if perr == nil || !strings.Contains(perr.Error(), "NotFound") {
		t.Fatalf("provider error: %v", perr)
	}
	h.admin.err = fmt.Errorf("operation error S3: HeadBucket, get identity: get credentials: %w", perr)
	code, out, errText := h.runInitCode(t, true, s3FirstKeys)
	all := out + errText
	if code != 1 || !strings.Contains(all, store.CredsFailed("recall-setup")) {
		t.Errorf("exit %d:\n%s", code, all)
	}
	if strings.Contains(all, fakeProcessSecret) {
		t.Errorf("printed the output:\n%s", all)
	}
	for _, not := range []string{"refused", "Once the profile has that grant"} {
		if strings.Contains(all, not) {
			t.Errorf("output has %q:\n%s", not, all)
		}
	}
	if n := len(h.calls("CreateBucket", "PutBucketPolicy")); n != 0 {
		t.Errorf("made %d bucket calls after a credential failure: %v", n, h.log)
	}
}

// archive-chats policy points to docs/store.md and says when init prints them.
func TestArchivePolicyRedirect(t *testing.T) {
	want := "docs/store.md has both IAM policies; recall init prints them before its summary whenever it sets up or joins an s3 store"
	if got := movedVerbs["policy"]; got != want {
		t.Errorf("policy redirect = %q", got)
	}
}
