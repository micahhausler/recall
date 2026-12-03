package s3setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

// otherKey encodes AWS's documented placeholder account 111122223333;
// computed outside the code under test, and split for secret scanners.
const otherKey = "AKIA" + "RTX3GSDSQAAAAAAA"

// vectorKey encodes account 123456789012; computed outside the code under
// test, and split so secret scanners don't flag it.
const vectorKey = "ASIA" + "RZPUZDIKAAAAAAAA"

// The provider's AccountID wins, then the key ID's, then neither; an
// old-format key ID carries no account.
func TestAccountID(t *testing.T) {
	for name, tc := range map[string]struct {
		c    aws.Credentials
		want string
		ok   bool
	}{
		"provider":   {aws.Credentials{AccountID: "123456789012", AccessKeyID: otherKey}, "123456789012", true},
		"long-term":  {aws.Credentials{AccessKeyID: "AKIA" + vectorKey[4:]}, "123456789012", true},
		"vector":     {aws.Credentials{AccessKeyID: vectorKey}, "123456789012", true},
		"old format": {aws.Credentials{AccessKeyID: "AKIAIOSFODNN7EXAMPLE"}, "", false},
		"neither":    {aws.Credentials{}, "", false},
		"other kind": {aws.Credentials{AccessKeyID: "AROAEXAMPLEEXAMPLE12"}, "", false},
		"short":      {aws.Credentials{AccessKeyID: "AKIA123"}, "", false},
		"not base32": {aws.Credentials{AccessKeyID: "ASIARZPUZDIKAAAAAAA1"}, "", false},
	} {
		got, ok := AccountID(tc.c)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: %q %v, want %q %v", name, got, ok, tc.want, tc.ok)
		}
	}
}

// The account comes from what loading the config read, with no call.
func TestConfigAccount(t *testing.T) {
	for name, tc := range map[string]struct {
		src  []interface{}
		want string
	}{
		"env key":        {[]interface{}{awsconfig.EnvConfig{Credentials: aws.Credentials{AccessKeyID: vectorKey, SecretAccessKey: "x"}}}, "123456789012"},
		"env account":    {[]interface{}{awsconfig.EnvConfig{Credentials: aws.Credentials{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", AccountID: "123456789012", SecretAccessKey: "x"}}}, "123456789012"},
		"aws_account_id": {[]interface{}{awsconfig.SharedConfig{Credentials: aws.Credentials{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "x", AccountID: "123456789012"}}}, "123456789012"},
		"sso":            {[]interface{}{awsconfig.SharedConfig{SSOAccountID: "123456789012"}}, "123456789012"},
		"role":           {[]interface{}{awsconfig.SharedConfig{RoleARN: "arn:aws:iam::123456789012:role/recall-setup"}}, "123456789012"},
		"static key":     {[]interface{}{awsconfig.SharedConfig{Credentials: aws.Credentials{AccessKeyID: "AKIA" + vectorKey[4:], SecretAccessKey: "x"}}}, "123456789012"},
		"old static key": {[]interface{}{awsconfig.SharedConfig{Credentials: aws.Credentials{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "x"}}}, ""},
		"process":        {[]interface{}{awsconfig.SharedConfig{CredentialProcess: "get-creds"}}, ""},
	} {
		t.Setenv("AWS_ACCOUNT_ID", "")
		got, ok := ConfigAccount(aws.Config{ConfigSources: tc.src}, "")
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: %q %v", name, got, ok)
		}
	}
}

// With no profile set in code, the environment's keys come before the
// profile's config, as the SDK's chain has them; AWS_ACCOUNT_ID alone names
// no credentials, so it names no account. With one, the SDK ignores the
// environment's credentials, and so does ConfigAccount.
func TestConfigAccountEnvVar(t *testing.T) {
	t.Setenv("AWS_ACCOUNT_ID", "111122223333")
	shared := []interface{}{awsconfig.SharedConfig{SSOAccountID: "123456789012"}}
	if got, _ := ConfigAccount(aws.Config{ConfigSources: shared}, ""); got != "123456789012" {
		t.Errorf("env var, no profile: %q", got)
	}
	withKeys := append([]interface{}{awsconfig.EnvConfig{Credentials: aws.Credentials{AccessKeyID: vectorKey, SecretAccessKey: "x"}}}, shared...)
	if got, _ := ConfigAccount(aws.Config{ConfigSources: withKeys}, ""); got != "123456789012" {
		t.Errorf("env keys, no profile: %q", got)
	}
	if got, _ := ConfigAccount(aws.Config{ConfigSources: shared}, "recall-run"); got != "123456789012" {
		t.Errorf("env var, a profile: %q", got)
	}
	envKey := []interface{}{awsconfig.EnvConfig{Credentials: aws.Credentials{AccessKeyID: "AKIA" + otherKey[4:], SecretAccessKey: "x"}}, shared[0]}
	if got, _ := ConfigAccount(aws.Config{ConfigSources: envKey}, "recall-run"); got != "123456789012" {
		t.Errorf("env keys, a profile: %q", got)
	}
	role := []interface{}{awsconfig.SharedConfig{RoleARN: "arn:aws:iam::123456789012:role/recall-run"}}
	if got, _ := ConfigAccount(aws.Config{ConfigSources: role}, "recall-run"); got != "123456789012" {
		t.Errorf("AWS_ACCOUNT_ID and a role_arn profile: %q", got)
	}
	if got, ok := ConfigAccount(aws.Config{}, "recall-run"); ok {
		t.Errorf("a profile naming nothing: %q", got)
	}
	if got, ok := ConfigAccount(aws.Config{}, ""); ok {
		t.Errorf("AWS_ACCOUNT_ID alone: %q", got)
	}
	webID := []interface{}{awsconfig.EnvConfig{WebIdentityTokenFilePath: "/token", RoleARN: "arn:aws:iam::111122223333:role/ci"}, shared[0]}
	if got, _ := ConfigAccount(aws.Config{ConfigSources: webID}, ""); got != "111122223333" {
		t.Errorf("env web identity, no profile: %q", got)
	}
}

// With AWS_PROFILE set and no profile in code, the account is the one
// the SDK's own chain signs with: AWS_PROFILE's, unless the environment
// holds static keys, which the SDK uses first.
func TestConfigAccountAWSProfile(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "config")
	data := "[default]\nregion = us-west-2\naws_account_id = 123456789012\n\n[profile other]\nregion = us-west-2\naws_access_key_id = AKIAIOSFODNN7EXAMPLE\naws_secret_access_key = x\naws_account_id = 111122223333\n"
	if err := os.WriteFile(cfgFile, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN"} {
		t.Setenv(k, "")
	}
	t.Setenv("AWS_CONFIG_FILE", cfgFile)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_PROFILE", "other")
	t.Setenv("AWS_ACCOUNT_ID", "123456789012")
	load := func() aws.Config {
		cfg, err := awsconfig.LoadDefaultConfig(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if got, ok := ConfigAccount(load(), ""); !ok || got != "111122223333" {
		t.Errorf("AWS_PROFILE and AWS_ACCOUNT_ID: %q %v", got, ok)
	}
	t.Setenv("AWS_ACCESS_KEY_ID", vectorKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", "x")
	t.Setenv("AWS_ACCOUNT_ID", "")
	cfg := load()
	creds, _ := cfg.Credentials.Retrieve(context.Background())
	if creds.AccessKeyID != vectorKey {
		t.Fatalf("the SDK signs with %q", creds.AccessKeyID)
	}
	if got, _ := ConfigAccount(cfg, ""); got != "123456789012" {
		t.Errorf("AWS_PROFILE and env keys: %q", got)
	}
}

// role_arn's account wins, since the SDK assumes the role after resolving
// the profile's own credentials, and environment keys count only with
// both a key ID and a secret; each loads a real config through the SDK.
func TestConfigAccountSDKOrder(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "config")
	data := "[default]\nregion = us-west-2\naws_access_key_id = AKIAIOSFODNN7EXAMPLE\naws_secret_access_key = x\naws_account_id = 123456789012\n\n" +
		"[profile sso-role]\nregion = us-west-2\nsso_account_id = 123456789012\nsso_region = us-west-2\nsso_start_url = https://example.com/start\nsso_role_name = r\n" +
		"role_arn = arn:aws:iam::111122223333:role/recall\n\n" +
		"[profile keys-role]\nregion = us-west-2\naws_access_key_id = AKIAIOSFODNN7EXAMPLE\naws_secret_access_key = x\naws_account_id = 123456789012\n" +
		"role_arn = arn:aws:iam::111122223333:role/recall\n"
	if err := os.WriteFile(cfgFile, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_PROFILE", "AWS_ACCOUNT_ID"} {
		t.Setenv(k, "")
	}
	t.Setenv("AWS_CONFIG_FILE", cfgFile)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	load := func(profile string) aws.Config {
		var opts []func(*awsconfig.LoadOptions) error
		if profile != "" {
			opts = append(opts, awsconfig.WithSharedConfigProfile(profile))
		}
		cfg, err := awsconfig.LoadDefaultConfig(context.Background(), opts...)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	for _, profile := range []string{"sso-role", "keys-role"} {
		if got, ok := ConfigAccount(load(profile), profile); !ok || got != "111122223333" {
			t.Errorf("%s: %q %v", profile, got, ok)
		}
	}
	t.Setenv("AWS_ACCESS_KEY_ID", vectorKey)
	if got, ok := ConfigAccount(load(""), ""); !ok || got != "123456789012" {
		t.Errorf("an environment key ID alone: %q %v", got, ok)
	}
}

// SDKLine is an error's last line, ARNs and account IDs kept for debugging.
func TestSDKLine(t *testing.T) {
	got := SDKLine(errors.New("operation error S3: CreateBucket\nUser: arn:aws:sts::123456789012:assumed-role/recall-setup/you is not authorized, account 123456789012"))
	if got != "User: arn:aws:sts::123456789012:assumed-role/recall-setup/you is not authorized, account 123456789012" {
		t.Errorf("got %q", got)
	}
}
