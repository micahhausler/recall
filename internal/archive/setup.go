package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/micahhausler/aws-iam-policy/policy"

	"github.com/micahhausler/recall/internal/store"
)

// S3Admin is every S3 call bucket setup makes; *s3.Client satisfies it.
// Tests use a fake, never real AWS.
type S3Admin interface {
	HeadBucket(ctx context.Context, in *s3.HeadBucketInput, opts ...func(*s3.Options)) (*s3.HeadBucketOutput, error)
	CreateBucket(ctx context.Context, in *s3.CreateBucketInput, opts ...func(*s3.Options)) (*s3.CreateBucketOutput, error)
	PutBucketPolicy(ctx context.Context, in *s3.PutBucketPolicyInput, opts ...func(*s3.Options)) (*s3.PutBucketPolicyOutput, error)
}

// Partition is the AWS partition a region is in.
func Partition(region string) string {
	switch {
	case strings.HasPrefix(region, "cn-"):
		return "aws-cn"
	case strings.HasPrefix(region, "us-gov-"):
		return "aws-us-gov"
	}
	return "aws"
}

// BucketARN is a bucket's ARN in its region's partition.
func BucketARN(bucket, region string) string {
	return "arn:" + Partition(region) + ":s3:::" + bucket
}

// HTTPSOnlyPolicy denies any request not made over TLS; its only
// Principal "*" is a Deny.
func HTTPSOnlyPolicy(bucket, region string) policy.Policy {
	arn := BucketARN(bucket, region)
	return policy.Policy{
		Version: policy.VersionLatest,
		Statements: policy.NewStatementOrSlice(policy.Statement{
			Sid:       "DenyInsecureTransport",
			Effect:    policy.EffectDeny,
			Principal: policy.NewGlobalPrincipal(),
			Action:    policy.NewStringOrSlice(true, "s3:*"),
			Resource:  policy.NewStringOrSlice(false, arn, arn+"/*"),
			Condition: map[string]map[string]*policy.ConditionValue{
				"Bool": {"aws:SecureTransport": policy.NewConditionValueString(true, "false")},
			},
		}),
	}
}

// Bucket is the one bucket init creates: in the account regional
// namespace when its name has that form, with the HTTPS-only policy.
type Bucket struct {
	API        S3Admin
	Name       string
	Region     string
	Namespaced bool
}

// Exists asks HeadBucket; a 404 is false with no error.
func (b *Bucket) Exists(ctx context.Context) (bool, error) {
	_, err := b.API.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(b.Name)})
	switch {
	case err == nil:
		return true, nil
	case store.CredsFailure(err):
		return false, err
	case IsNotFound(err):
		return false, nil
	case IsDenied(err):
		return false, fmt.Errorf("HeadBucket on %s was refused: the name is another account's, or the setup profile lacks s3:ListBucket on %s", b.Name, BucketARN(b.Name, b.Region))
	}
	return false, fmt.Errorf("HeadBucket on %s: %s", b.Name, SDKLine(err))
}

// Calls names the calls a setup makes, for the summary and --dry-run.
func (b *Bucket) Calls() []string {
	c := "CreateBucket " + b.Name + " in " + b.Region
	if b.Namespaced {
		c += ", in the account regional namespace"
	}
	return []string{
		"HeadBucket " + b.Name + ", to see whether it exists",
		c + ", when it doesn't",
		"PutBucketPolicy on " + b.Name + ", only when this run created it: deny every request not made over HTTPS",
	}
}

// ErrNoPolicy: CreateBucket succeeded and PutBucketPolicy didn't.
var ErrNoPolicy = errors.New("the bucket exists without its HTTPS-only policy")

// Create creates the bucket and puts its HTTPS-only policy; a refused
// policy wraps ErrNoPolicy.
func (b *Bucket) Create(ctx context.Context) error {
	in := &s3.CreateBucketInput{Bucket: aws.String(b.Name)}
	if b.Namespaced {
		in.BucketNamespace = types.BucketNamespaceAccountRegional
	}
	if b.Region != "us-east-1" {
		in.CreateBucketConfiguration = &types.CreateBucketConfiguration{
			LocationConstraint: types.BucketLocationConstraint(b.Region),
		}
	}
	if _, err := b.API.CreateBucket(ctx, in); err != nil {
		return callErr("CreateBucket", "s3:CreateBucket on "+BucketARN(b.Name, b.Region), err)
	}
	if err := b.putPolicy(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrNoPolicy, err)
	}
	return nil
}

// putPolicy puts the HTTPS-only policy on the bucket Create just made.
func (b *Bucket) putPolicy(ctx context.Context) error {
	doc, err := json.Marshal(HTTPSOnlyPolicy(b.Name, b.Region))
	if err != nil {
		return err
	}
	if _, err := b.API.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String(b.Name), Policy: aws.String(string(doc))}); err != nil {
		return callErr("PutBucketPolicy", "s3:PutBucketPolicy on "+BucketARN(b.Name, b.Region), err)
	}
	return nil
}

// callErr names the permission a refused call lacked.
func callErr(call, grant string, err error) error {
	if store.CredsFailure(err) {
		return err
	}
	if IsDenied(err) {
		return fmt.Errorf("%s was refused; the setup profile needs %s", call, grant)
	}
	return fmt.Errorf("%s: %s", call, SDKLine(err))
}

// WriteCheckKey is the object a write check puts and deletes; no code
// lists learn/.
func WriteCheckKey(host string) string { return "learn/write-check/" + host }

// checkHost refuses a host that would leave learn/write-check/.
func checkHost(host string) error {
	if host == "" || strings.ContainsAny(host, `/\`) || strings.Contains(host, "..") {
		return fmt.Errorf("host %q can't name a write-check key: it is empty or holds /, \\, or ..", host)
	}
	return nil
}

// IsDenied reports a 403 or AccessDenied from S3; a failure to get
// credentials, such as an AssumeRole 403, isn't one.
func IsDenied(err error) bool {
	if err == nil || store.CredsFailure(err) || store.Safe(err, "") != err {
		return false
	}
	var ae smithy.APIError
	if errors.As(err, &ae) && (ae.ErrorCode() == "AccessDenied" || ae.ErrorCode() == "Forbidden") {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "AccessDenied") || strings.Contains(msg, "StatusCode: 403") || strings.Contains(msg, "Forbidden")
}

// IsNotFound reports a 404, NotFound, or NoSuchBucket.
func IsNotFound(err error) bool {
	if err == nil {
		return false
	}
	var nf *types.NotFound
	var nb *types.NoSuchBucket
	if errors.As(err, &nf) || errors.As(err, &nb) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "StatusCode: 404") || strings.Contains(msg, "NotFound") || strings.Contains(msg, "NoSuchBucket")
}

// LastLine is an error's last line.
func LastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}
