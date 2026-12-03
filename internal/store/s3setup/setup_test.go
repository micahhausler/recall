package s3setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/micahhausler/aws-iam-policy/policy"

	"github.com/micahhausler/recall/internal/store"
)

// fakeAdmin records bucket calls.
type fakeAdmin struct {
	exists                        bool
	headErr, createErr, policyErr error
	calls                         []string
	create                        *s3.CreateBucketInput
	policy                        string
}

func (f *fakeAdmin) HeadBucket(ctx context.Context, in *s3.HeadBucketInput, opts ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
	f.calls = append(f.calls, "HeadBucket")
	if f.headErr != nil {
		return nil, f.headErr
	}
	if f.exists {
		return &s3.HeadBucketOutput{}, nil
	}
	return nil, &types.NotFound{}
}

func (f *fakeAdmin) CreateBucket(ctx context.Context, in *s3.CreateBucketInput, opts ...func(*s3.Options)) (*s3.CreateBucketOutput, error) {
	f.calls = append(f.calls, "CreateBucket")
	f.create = in
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.exists = true
	return &s3.CreateBucketOutput{}, nil
}

func (f *fakeAdmin) PutBucketPolicy(ctx context.Context, in *s3.PutBucketPolicyInput, opts ...func(*s3.Options)) (*s3.PutBucketPolicyOutput, error) {
	f.calls = append(f.calls, "PutBucketPolicy")
	f.policy = aws.ToString(in.Policy)
	return &s3.PutBucketPolicyOutput{}, f.policyErr
}

var denied = &smithy.GenericAPIError{Code: "AccessDenied", Message: "Access Denied"}

const bkt = "chat-archive-123456789012-us-west-2-an"

// A new bucket: HeadBucket, CreateBucket in the namespace with no
// ownership header, then the HTTPS-only policy, and nothing else.
func TestBucketCreate(t *testing.T) {
	f := &fakeAdmin{}
	b := &Bucket{API: f, Name: bkt, Region: "us-west-2", Namespaced: true}
	exists, err := b.Exists(context.Background())
	if err != nil || exists {
		t.Fatalf("exists %v, %v", exists, err)
	}
	if err := b.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, " "); got != "HeadBucket CreateBucket PutBucketPolicy" {
		t.Errorf("calls = %s", got)
	}
	in := f.create
	if in.BucketNamespace != types.BucketNamespaceAccountRegional || in.ObjectOwnership != "" || in.ACL != "" ||
		in.CreateBucketConfiguration == nil || in.CreateBucketConfiguration.LocationConstraint != "us-west-2" {
		t.Errorf("create = %+v", in)
	}
	var got policy.Policy
	if err := json.Unmarshal([]byte(f.policy), &got); err != nil {
		t.Fatal(err)
	}
	want := HTTPSOnlyPolicy(bkt, "us-west-2")
	if !want.Equal(&got) {
		t.Errorf("policy = %s", f.policy)
	}
	if calls := b.Calls(); len(calls) != 3 || !strings.HasPrefix(calls[0], "HeadBucket") || !strings.Contains(calls[1], "account regional namespace") {
		t.Errorf("calls named = %v", calls)
	}
}

// us-east-1 takes no location constraint; a name outside the namespace
// form creates outside it.
func TestBucketUsEast1(t *testing.T) {
	f := &fakeAdmin{}
	b := &Bucket{API: f, Name: "mine", Region: "us-east-1"}
	if err := b.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.create.CreateBucketConfiguration != nil || f.create.BucketNamespace != "" {
		t.Errorf("create = %+v", f.create)
	}
}

// A refusal names the grant the setup profile lacks, and another error
// keeps its last line.
func TestBucketDenied(t *testing.T) {
	for name, tc := range map[string]struct {
		f    *fakeAdmin
		want string
	}{
		"head":   {&fakeAdmin{headErr: denied}, "s3:ListBucket on arn:aws:s3:::" + bkt},
		"create": {&fakeAdmin{createErr: denied}, "s3:CreateBucket on arn:aws:s3:::" + bkt},
		"policy": {&fakeAdmin{policyErr: denied}, "s3:PutBucketPolicy on arn:aws:s3:::" + bkt},
		"other":  {&fakeAdmin{createErr: errors.New("BucketAlreadyExists: arn:aws:sts::123456789012:assumed-role/r/s")}, "CreateBucket: BucketAlreadyExists: arn:aws:sts::123456789012:assumed-role/r/s"},
	} {
		b := &Bucket{API: tc.f, Name: bkt, Region: "us-west-2", Namespaced: true}
		exists, err := b.Exists(context.Background())
		if err == nil && !exists {
			err = b.Create(context.Background())
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// A refused policy after a created bucket says the bucket exists.
func TestBucketCreatedWithoutPolicy(t *testing.T) {
	f := &fakeAdmin{policyErr: denied}
	b := &Bucket{API: f, Name: bkt, Region: "us-west-2", Namespaced: true}
	err := b.Create(context.Background())
	if !errors.Is(err, ErrNoPolicy) || !f.exists {
		t.Errorf("err = %v, exists %v", err, f.exists)
	}
	f = &fakeAdmin{createErr: denied}
	if err := (&Bucket{API: f, Name: bkt, Region: "us-west-2"}).Create(context.Background()); errors.Is(err, ErrNoPolicy) {
		t.Errorf("a refused create reads as created: %v", err)
	}
}

// A write check refuses a host that would leave learn/write-check/, before any call.
func TestWriteCheckHost(t *testing.T) {
	for _, host := range []string{"a/b", `a\b`, "..", "a..b", "../ledger/x", ""} {
		w := &writer{}
		if err := WriteCheck(context.Background(), w, bkt, "us-west-2", host); err == nil || len(w.calls) != 0 {
			t.Errorf("%q: %v, calls %v", host, err, w.calls)
		}
	}
}

// Init prints both policies, each with who needs it.
func TestPrintPolicies(t *testing.T) {
	if len(SetupActions) != 3 {
		t.Errorf("setup actions = %v", SetupActions)
	}
	var out bytes.Buffer
	if err := PrintPolicies(&out, bkt, "us-west-2", []string{"claude"}, 0); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"The setup profile needs at least this IAM policy", "The run profile needs this one", `"s3:CreateBucket"`, "learn/write-check/*"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("printed policies miss %q:\n%s", want, out.String())
		}
	}
}

// Every ARN recall prints or sends is in its region's partition.
func TestPartitionARNs(t *testing.T) {
	for region, want := range map[string]string{"cn-north-1": "arn:aws-cn:s3:::b", "us-gov-west-1": "arn:aws-us-gov:s3:::b", "us-west-2": "arn:aws:s3:::b"} {
		var out bytes.Buffer
		if err := PrintPolicies(&out, "b", region, []string{"claude"}, 0); err != nil {
			t.Fatal(err)
		}
		doc, _ := json.Marshal(HTTPSOnlyPolicy("b", region))
		err := WriteCheck(context.Background(), &writer{deny: "put"}, "b", region, "laptop-a")
		for name, got := range map[string]string{"policies": out.String(), "https": string(doc), "write check": err.Error()} {
			if !strings.Contains(got, `"`+want+`"`) && !strings.Contains(got, want+"/") && !strings.Contains(got, want+`/learn`) {
				t.Errorf("%s %s lacks %s:\n%s", region, name, want, got)
			}
			if want != "arn:aws:s3:::b" && strings.Contains(got, "arn:aws:s3:::") {
				t.Errorf("%s %s names the aws partition:\n%s", region, name, got)
			}
		}
		f := &fakeAdmin{createErr: denied}
		cerr := (&Bucket{API: f, Name: "b", Region: region}).Create(context.Background())
		if cerr == nil || !strings.Contains(cerr.Error(), want) {
			t.Errorf("%s create: %v", region, cerr)
		}
	}
}

// writer records a write check and refuses what deny names.
type writer struct {
	calls []string
	deny  string
}

func (w *writer) Put(ctx context.Context, key string, r io.Reader) error {
	w.calls = append(w.calls, "Put "+key)
	if w.deny == "put" {
		return denied
	}
	return nil
}

func (w *writer) Delete(ctx context.Context, key string) error {
	w.calls = append(w.calls, "Delete "+key)
	if w.deny == "delete" {
		return errors.Join(errors.New("operation error S3: DeleteObject"), denied)
	}
	return nil
}

// The write check puts and deletes one key under learn/write-check/, and
// a refusal names the action.
func TestWriteCheck(t *testing.T) {
	w := &writer{}
	if err := WriteCheck(context.Background(), w, bkt, "us-west-2", "laptop-a"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(w.calls, ", "); got != "Put learn/write-check/laptop-a, Delete learn/write-check/laptop-a" {
		t.Errorf("calls = %s", got)
	}
	for deny, want := range map[string]string{
		"put":    "s3:PutObject on arn:aws:s3:::" + bkt + "/learn/write-check/*",
		"delete": "s3:DeleteObject on arn:aws:s3:::" + bkt + "/learn/write-check/*",
	} {
		err := WriteCheck(context.Background(), &writer{deny: deny}, bkt, "us-west-2", "laptop-a")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s denied: %v", deny, err)
		}
	}
}

// An AssumeRole 403 while getting credentials isn't a refused S3 call.
func TestIsDeniedSkipsCredsFailures(t *testing.T) {
	sts := errors.New("operation error S3: PutObject, get identity: get credentials: failed to refresh cached credentials, operation error STS: AssumeRole, https response error StatusCode: 403, api error AccessDenied: not authorized")
	if store.IsDenied(sts) || store.IsDenied(store.CredsError("recall-run", sts)) {
		t.Error("a credentials failure reads as a refusal")
	}
	if !store.IsDenied(errors.New("operation error S3: PutObject, https response error StatusCode: 403, api error AccessDenied: Access Denied")) {
		t.Error("an S3 refusal doesn't read as one")
	}
}
