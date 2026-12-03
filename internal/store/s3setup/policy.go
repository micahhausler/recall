package s3setup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/micahhausler/aws-iam-policy/policy"

	"github.com/micahhausler/recall/internal/store"
	"github.com/micahhausler/recall/internal/wrap"
)

// SetupActions is every IAM action init's bucket setup needs, once per
// account; CreateBucket sends no ownership header, so it needs no more.
var SetupActions = []string{"s3:CreateBucket", "s3:PutBucketPolicy", "s3:ListBucket"}

// SetupPolicy is the setup profile's policy: create the bucket, put its
// policy, and see whether it exists.
func SetupPolicy(bucket, region string) policy.Policy {
	return policy.Policy{
		Version: policy.VersionLatest,
		Statements: policy.NewStatementOrSlice(policy.Statement{
			Sid:      "RecallBucketSetup",
			Effect:   policy.EffectAllow,
			Action:   policy.NewStringOrSlice(false, SetupActions...),
			Resource: policy.NewStringOrSlice(true, BucketARN(bucket, region)),
		}),
	}
}

// RunPolicy is the one policy every machine's run profile needs: uploads,
// reads, the claim and ledger writes any machine may take on with
// `recall init --claim`, and the write check.
func RunPolicy(bucket, region string, harnesses []string) policy.Policy {
	arn := BucketARN(bucket, region)
	var objects []string
	for _, h := range harnesses {
		objects = append(objects, arn+"/"+h+"/*")
	}
	objects = append(objects, arn+"/analysis/*", arn+"/ledger/*", arn+"/"+store.ReducerKey, arn+"/"+store.ProposerKey)
	return policy.Policy{
		Version: policy.VersionLatest,
		Statements: policy.NewStatementOrSlice(
			// Unconditioned, so HeadObject on a missing key answers 404.
			policy.Statement{
				Sid:      "ListRecallBucket",
				Effect:   policy.EffectAllow,
				Action:   policy.NewStringOrSlice(true, "s3:ListBucket"),
				Resource: policy.NewStringOrSlice(true, arn),
			},
			policy.Statement{
				Sid:      "ReadRecallObjects",
				Effect:   policy.EffectAllow,
				Action:   policy.NewStringOrSlice(true, "s3:GetObject"),
				Resource: policy.NewStringOrSlice(false, objects...),
			},
			policy.Statement{
				Sid:      "WriteRecallObjects",
				Effect:   policy.EffectAllow,
				Action:   policy.NewStringOrSlice(true, "s3:PutObject"),
				Resource: policy.NewStringOrSlice(false, objects...),
			},
			policy.Statement{
				Sid:      "ProposingMachinePrunesFoldedReviews",
				Effect:   policy.EffectAllow,
				Action:   policy.NewStringOrSlice(true, "s3:DeleteObject"),
				Resource: policy.NewStringOrSlice(true, arn+"/analysis/reviews/*"),
			},
			policy.Statement{
				Sid:      "InitWriteCheck",
				Effect:   policy.EffectAllow,
				Action:   policy.NewStringOrSlice(false, "s3:PutObject", "s3:DeleteObject"),
				Resource: policy.NewStringOrSlice(true, arn+"/learn/write-check/*"),
			},
		),
	}
}

// PrintPolicies writes both policies, each with the line that says who
// needs it wrapped to width.
func PrintPolicies(out io.Writer, bucket, region string, harnesses []string, width int) error {
	for _, p := range []struct {
		what string
		doc  policy.Policy
	}{
		{"The setup profile needs at least this IAM policy, used once to create the bucket and never saved:", SetupPolicy(bucket, region)},
		{"The run profile needs this one, on every machine:", RunPolicy(bucket, region, harnesses)},
	} {
		data, err := json.MarshalIndent(p.doc, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s\n%s\n", wrap.Line(p.what, width), data)
	}
	return nil
}

// ObjectWriter is the two store calls a write check makes.
type ObjectWriter interface {
	Put(ctx context.Context, key string, r io.Reader) error
	Delete(ctx context.Context, key string) error
}

// WriteCheck puts and deletes WriteCheckKey(host), and names the grant a
// refused call lacked.
func WriteCheck(ctx context.Context, w ObjectWriter, bucket, region, host string) error {
	if err := checkHost(host); err != nil {
		return err
	}
	key := WriteCheckKey(host)
	grant := func(action string) string {
		return action + " on " + BucketARN(bucket, region) + "/learn/write-check/*"
	}
	if err := w.Put(ctx, key, strings.NewReader("")); err != nil {
		if store.CredsFailure(err) {
			return err
		}
		if store.IsDenied(err) {
			return fmt.Errorf("writing %s was refused; the run profile needs %s", key, grant("s3:PutObject"))
		}
		return fmt.Errorf("writing %s: %s", key, SDKLine(err))
	}
	if err := w.Delete(ctx, key); err != nil {
		if store.CredsFailure(err) {
			return err
		}
		if store.IsDenied(err) {
			return fmt.Errorf("deleting %s was refused; the run profile needs %s", key, grant("s3:DeleteObject"))
		}
		return fmt.Errorf("deleting %s: %s", key, SDKLine(err))
	}
	return nil
}
