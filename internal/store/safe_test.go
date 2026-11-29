package store

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/processcreds"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/micahhausler/recall/internal/config"
)

const fakeSecret = "not-a-real-secret-value"

// processScript writes a credential_process that prints out and exits
// with code.
func processScript(t *testing.T, out string, code int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "creds.sh")
	body := fmt.Sprintf("#!/bin/sh\ncat <<'EOF'\n%s\nEOF\nexit %d\n", out, code)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// badOutputs are credential_process outputs the SDK refuses, each with
// the secret in it.
var badOutputs = map[string]string{
	"malformed JSON":   `{"Version": 1, "SecretAccessKey": "` + fakeSecret + `",`,
	"bad Expiration":   `{"Version": 1, "AccessKeyId": "AKIDEXAMPLE", "SecretAccessKey": "` + fakeSecret + `", "Expiration": "2026-11-28T12:00:00"}`,
	"string Version":   `{"Version": "1", "AccessKeyId": "AKIDEXAMPLE", "SecretAccessKey": "` + fakeSecret + `"}`,
	"trailing garbage": `{"Version": 1, "AccessKeyId": "AKIDEXAMPLE", "SecretAccessKey": "` + fakeSecret + `"} junk`,
}

// Any credential_process failure prints as one line naming the profile.
func TestSafeHidesProcessOutput(t *testing.T) {
	errs := map[string]error{}
	for name, out := range badOutputs {
		_, errs[name] = aws.NewCredentialsCache(processcreds.NewProvider(processScript(t, out, 0))).Retrieve(context.Background())
	}
	_, errs["exit"] = processcreds.NewProvider(processScript(t, fakeSecret, 3)).Retrieve(context.Background())
	for name, err := range errs {
		if err == nil || (name != "exit" && !strings.Contains(err.Error(), fakeSecret)) {
			t.Fatalf("%s: the provider's error doesn't carry the output: %v", name, err)
		}
		err = fmt.Errorf("operation error S3: PutObject, get identity: get credentials: %w", err)
		if got := Safe(err, "broken").Error(); got != CredsFailed("broken") {
			t.Errorf("%s: %q", name, got)
		}
		if got := SafeText(err); strings.Contains(got, fakeSecret) || !strings.Contains(got, "credentials didn't work") {
			t.Errorf("%s text: %q", name, got)
		}
	}
	plain := fmt.Errorf("User: arn:aws:iam::123456789012:user/you is not authorized")
	if Safe(plain, "p") != plain || SafeText(plain) != plain.Error() {
		t.Error("an error with no credential_process failure changed")
	}
	if Safe(nil, "p") != nil || SafeText(nil) != "" {
		t.Error("nil changed")
	}
}

// Every error the s3 store returns is already safe to print.
func TestS3StoreErrorsAreSafe(t *testing.T) {
	isolateAWS(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a request reached the server: %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()
	cfgFile := os.Getenv("AWS_CONFIG_FILE")
	data := "[profile broken]\nregion = us-west-2\ncredential_process = " + processScript(t, badOutputs["malformed JSON"], 0) + "\n"
	if err := os.WriteFile(cfgFile, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := Open(ctx, config.StoreSettings{Kind: "s3", S3: config.S3Settings{Profile: "broken", Region: "us-west-2", Bucket: "bkt", Endpoint: server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	var errs []error
	errs = append(errs, st.PutIfAbsent(ctx, "k", strings.NewReader("v")), st.Put(ctx, "k", strings.NewReader("v")), st.Delete(ctx, "k"))
	_, e := st.Get(ctx, "k")
	errs = append(errs, e)
	_, e = st.List(ctx, "p/")
	errs = append(errs, e)
	_, e = st.Head(ctx, "k")
	errs = append(errs, e)
	for i, err := range errs {
		if err == nil || err.Error() != CredsFailed("broken") {
			t.Errorf("call %d: %v", i, err)
		}
	}
}

// A credential check fails as the fixed line for any cause, and the s3
// store checks its own client's credentials.
func TestCheckCreds(t *testing.T) {
	cause := fmt.Errorf("operation error STS: AssumeRole, StatusCode: 403")
	cfg := aws.Config{Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return aws.Credentials{}, cause })}
	err := CheckCreds(context.Background(), cfg, "recall-run")
	if err == nil || err.Error() != "the AWS profile recall-run's credentials didn't work" || !CredsFailure(err) || !errors.Is(err, cause) {
		t.Errorf("failing provider: %v", err)
	}
	if err := CheckCreds(context.Background(), aws.Config{}, ""); err == nil || err.Error() != "the default credential chain's credentials didn't work" {
		t.Errorf("no provider: %v", err)
	}
	ok := aws.Config{Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "a", SecretAccessKey: "b"}, nil
	})}
	if err := CheckCreds(context.Background(), ok, "p"); err != nil {
		t.Errorf("working provider: %v", err)
	}
	st := NewS3(s3.NewFromConfig(cfg), "bkt")
	st.profile = "recall-run"
	if err := CheckStoreCreds(context.Background(), st); !CredsFailure(err) {
		t.Errorf("s3 store: %v", err)
	}
	if err := CheckStoreCreds(context.Background(), NewMem()); err != nil {
		t.Errorf("mem store: %v", err)
	}
}

// Two configs for one profile share its credential cache, so the
// credential_process runs once.
func TestAWSConfigSharesCredsPerProfile(t *testing.T) {
	isolateAWS(t)
	counter := filepath.Join(t.TempDir(), "runs")
	script := filepath.Join(t.TempDir(), "creds.sh")
	body := "#!/bin/sh\necho run >> " + counter + "\n" +
		`echo '{"Version": 1, "AccessKeyId": "AKIDEXAMPLE", "SecretAccessKey": "` + fakeSecret + `"}'` + "\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	data := "[profile recall-run]\nregion = us-west-2\ncredential_process = " + script + "\n"
	if err := os.WriteFile(os.Getenv("AWS_CONFIG_FILE"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, region := range []string{"", "us-west-2"} {
		cfg, err := AWSConfig(ctx, config.S3Settings{Profile: "recall-run", Region: region})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := os.ReadFile(counter); strings.Count(string(got), "run") != 1 {
		t.Errorf("credential_process ran %d times, want once", strings.Count(string(got), "run"))
	}
}

// A failure to get credentials inside an S3 call, such as an AssumeRole
// 403, prints as the fixed line naming the profile.
func TestSafeCredsRetrieval(t *testing.T) {
	for _, msg := range []string{
		"operation error S3: GetObject, get identity: get credentials: failed to refresh cached credentials, operation error STS: AssumeRole, https response error StatusCode: 403, api error AccessDenied: not authorized",
		"failed to refresh cached credentials, no EC2 IMDS role found",
	} {
		err := Safe(errors.New(msg), "recall-run")
		if !CredsFailure(err) || err.Error() != CredsFailed("recall-run") {
			t.Errorf("%q: %v", msg, err)
		}
	}
	plain := errors.New("operation error S3: GetObject, https response error StatusCode: 403, api error AccessDenied: Access Denied")
	if err := Safe(plain, "recall-run"); err != plain {
		t.Errorf("an S3 refusal changed: %v", err)
	}
}
