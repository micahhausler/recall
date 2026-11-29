package store

import (
	"context"
	"errors"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/processcreds"
)

// safeError replaces a credential_process failure, which may quote the
// process's output and so its keys, with one plain line; Unwrap keeps
// the chain for errors.Is and errors.As.
type safeError struct {
	msg string
	err error
}

func (e *safeError) Error() string { return e.msg }
func (e *safeError) Unwrap() error { return e.err }

// CredsFailed is the one line a credentials failure prints as.
func CredsFailed(profile string) string {
	if profile == "" {
		return "the default credential chain's credentials didn't work"
	}
	return "the AWS profile " + profile + "'s credentials didn't work"
}

// CredsError is err as a credentials failure: CredsFailed(profile), which
// CredsFailure recognizes.
func CredsError(profile string, err error) error {
	return &safeError{msg: CredsFailed(profile), err: err}
}

// CheckCreds retrieves cfg's credentials once; any failure is a
// CredsError, so nothing after it reads it as a refusal or a 404.
func CheckCreds(ctx context.Context, cfg aws.Config, profile string) error {
	if cfg.Credentials == nil {
		return CredsError(profile, errors.New("no credentials"))
	}
	if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
		return CredsError(profile, err)
	}
	return nil
}

// CredentialChecker is a store whose calls need credentials.
type CredentialChecker interface {
	CheckCredentials(ctx context.Context) error
}

// CheckStoreCreds checks st's credentials when it has any.
func CheckStoreCreds(ctx context.Context, st Store) error {
	if c, ok := st.(CredentialChecker); ok {
		return c.CheckCredentials(ctx)
	}
	return nil
}

// Safe is err, or CredsFailed(profile) when err is a failure to get
// credentials, such as a credential_process's or an AssumeRole's.
func Safe(err error, profile string) error {
	var se *safeError
	if err == nil || errors.As(err, &se) || !credsRetrieval(err) {
		return err
	}
	return CredsError(profile, err)
}

// credsRetrieval: err is the SDK failing to get credentials, before any
// call reached S3.
func credsRetrieval(err error) bool {
	var pe *processcreds.ProviderError
	if errors.As(err, &pe) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "get identity: get credentials") || strings.Contains(msg, "failed to refresh cached credentials")
}

// CredsFailure reports an error Safe or CredsError made.
func CredsFailure(err error) bool {
	var se *safeError
	return errors.As(err, &se)
}

// SafeText is err's text, with a credentials failure Safe didn't already
// replace printed as one plain line.
func SafeText(err error) string {
	if err == nil {
		return ""
	}
	var se *safeError
	if !errors.As(err, &se) && credsRetrieval(err) {
		return "the AWS credentials didn't work"
	}
	return err.Error()
}
