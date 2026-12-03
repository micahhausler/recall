package s3setup

import (
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/micahhausler/recall/internal/store"
)

// AccountID is the account the credentials belong to, with no call: the
// provider's AccountID when it fills one, else the account a current
// AKIA or ASIA access key ID encodes; false when neither says.
func AccountID(c aws.Credentials) (string, bool) {
	if c.AccountID != "" {
		return c.AccountID, true
	}
	return KeyAccount(c.AccessKeyID)
}

var keyIDRE = regexp.MustCompile(`^A[KS]IA[A-Z2-7]{16}$`)

// KeyAccount decodes the account from an access key ID: bits 7 through
// 46 of the base32 after the four-letter prefix. Older key IDs, whose
// first decoded bit is clear, carry no account.
func KeyAccount(keyID string) (string, bool) {
	if !keyIDRE.MatchString(keyID) {
		return "", false
	}
	raw, err := base32.StdEncoding.DecodeString(keyID[4:])
	if err != nil || len(raw) < 6 || raw[0]&0x80 == 0 {
		return "", false
	}
	var b [8]byte
	copy(b[2:], raw[:6])
	n := (binary.BigEndian.Uint64(b[:]) & 0x7fffffffff80) >> 7
	if n == 0 || n > 999999999999 {
		return "", false
	}
	return fmt.Sprintf("%012d", n), true
}

var roleAccountRE = regexp.MustCompile(`^arn:aws[a-z-]*:iam::([0-9]{12}):`)

// ConfigAccount reads the account from what loading cfg read, without
// retrieving credentials, in the SDK's own order. With no profile set in
// code, the environment's static keys, both ID and secret, come first, then
// its web identity role, then the profile AWS_PROFILE or default names.
// In a profile, role_arn wins, since the SDK assumes it last; then static
// keys, with aws_account_id or the account the key ID encodes; then
// sso_account_id. False when none says.
func ConfigAccount(cfg aws.Config, profile string) (string, bool) {
	for _, src := range cfg.ConfigSources {
		env, ok := src.(awsconfig.EnvConfig)
		if !ok || profile != "" {
			continue
		}
		switch {
		case env.Credentials.HasKeys():
			return AccountID(env.Credentials)
		case env.WebIdentityTokenFilePath != "":
			return roleAccount(env.RoleARN)
		}
	}
	for _, src := range cfg.ConfigSources {
		sc, ok := src.(awsconfig.SharedConfig)
		if !ok {
			continue
		}
		switch {
		case sc.RoleARN != "":
			return roleAccount(sc.RoleARN)
		case sc.Credentials.HasKeys():
			return AccountID(sc.Credentials)
		case sc.SSOAccountID != "":
			return sc.SSOAccountID, true
		}
	}
	return "", false
}

func roleAccount(arn string) (string, bool) {
	if m := roleAccountRE.FindStringSubmatch(arn); m != nil {
		return m[1], true
	}
	return "", false
}

// SDKLine is an AWS error's last line, as ErrText prints it.
func SDKLine(err error) string {
	return strings.TrimSpace(LastLine(ErrText(err)))
}

// ErrText is err's text with any credential_process output left out
// (store.SafeText); every AWS error recall prints goes through it, or
// through store.Safe at its source. ARNs and account IDs stay.
func ErrText(err error) string { return store.SafeText(err) }
