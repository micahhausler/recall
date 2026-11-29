package archive

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/processcreds"
)

const fakeSecret = "not-a-real-secret-value"

// processErr is the error a credential_process with malformed output
// returns, through the SDK's own provider and cache.
func processErr(t *testing.T) error {
	t.Helper()
	script := filepath.Join(t.TempDir(), "creds.sh")
	body := "#!/bin/sh\nprintf '{\"Version\": 1, \"SecretAccessKey\": \"" + fakeSecret + "\",\\n\"SessionToken\": \"" + fakeSecret + "\"'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := aws.NewCredentialsCache(processcreds.NewProvider(script)).Retrieve(context.Background())
	if err == nil || !strings.Contains(err.Error(), fakeSecret) {
		t.Fatalf("the provider's error doesn't carry the output: %v", err)
	}
	return fmt.Errorf("operation error S3: PutObject, get identity: get credentials: %w", err)
}

// ErrText drops a credential_process's output and keeps the rest.
func TestErrTextHidesProcessOutput(t *testing.T) {
	err := processErr(t)
	for name, got := range map[string]string{"text": ErrText(err), "line": SDKLine(err)} {
		if strings.Contains(got, fakeSecret) || !strings.Contains(got, "the AWS credentials didn't work") {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := ErrText(fmt.Errorf("User: arn:aws:iam::123456789012:user/you is not authorized")); !strings.Contains(got, "arn:aws:iam::123456789012:user/you") {
		t.Errorf("dropped an ARN: %q", got)
	}
	if ErrText(nil) != "" {
		t.Error("nil isn't empty")
	}
}
