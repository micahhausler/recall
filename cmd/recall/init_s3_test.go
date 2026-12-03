package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/micahhausler/aws-iam-policy/policy"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/store"
	"github.com/micahhausler/recall/internal/store/s3setup"
)

const testBucket = "chat-archive-123456789012-us-west-2-an"

// fakeS3Admin records bucket calls into the shared log.
type fakeS3Admin struct {
	log    *[]string
	exists bool
	create *s3.CreateBucketInput
	policy string
	deny   string
	// err fails every call, such as with the credentials.
	err error
}

func (f *fakeS3Admin) HeadBucket(ctx context.Context, in *s3.HeadBucketInput, opts ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
	*f.log = append(*f.log, "HeadBucket "+aws.ToString(in.Bucket))
	if f.err != nil {
		return nil, f.err
	}
	if f.exists {
		return &s3.HeadBucketOutput{}, nil
	}
	return nil, &types.NotFound{}
}

func (f *fakeS3Admin) CreateBucket(ctx context.Context, in *s3.CreateBucketInput, opts ...func(*s3.Options)) (*s3.CreateBucketOutput, error) {
	*f.log = append(*f.log, "CreateBucket "+aws.ToString(in.Bucket))
	f.create = in
	if f.err != nil {
		return nil, f.err
	}
	if f.deny == "CreateBucket" {
		return nil, errors.New("api error AccessDenied: Access Denied")
	}
	f.exists = true
	return &s3.CreateBucketOutput{}, nil
}

func (f *fakeS3Admin) PutBucketPolicy(ctx context.Context, in *s3.PutBucketPolicyInput, opts ...func(*s3.Options)) (*s3.PutBucketPolicyOutput, error) {
	*f.log = append(*f.log, "PutBucketPolicy "+aws.ToString(in.Bucket))
	if f.deny == "PutBucketPolicy" {
		return nil, errors.New("api error AccessDenied: Access Denied")
	}
	f.policy = aws.ToString(in.Policy)
	return &s3.PutBucketPolicyOutput{}, nil
}

// s3Init is an init home whose AWS is fakes: a ~/.aws/config fixture,
// credentials that name 123456789012, a bucket admin, and an s3 store
// over a Mem, all logging to one list.
type s3Init struct {
	*initHome
	log      []string
	admin    *fakeS3Admin
	mem      *store.Mem
	deny     func(op, key string) bool
	profiles []string // loaded, in order
	creds    aws.Credentials
	regions  map[string]string
	// account is what the profile's config names; retrieved counts
	// credential retrievals; loadErr fails loading the config.
	account   string
	retrieved int
	loadErr   error
	// credErr fails retrieving credentials; runCreds fails the run
	// profile's store credential check.
	credErr, runCreds error
}

const awsConfigFixture = `[default]
region = us-east-1

[profile recall-setup]
region = us-west-2

[profile recall-run]
region = us-west-2

[sso-session corp]
sso_region = us-west-2

[profile noregion]
`

func newS3Init(t *testing.T, sessions map[string]string) *s3Init {
	t.Helper()
	h := &s3Init{initHome: newInitHome(t, sessions), mem: store.NewMem(),
		creds:   aws.Credentials{AccessKeyID: "AKIAEXAMPLEEXAMPLE12", SecretAccessKey: "x", AccountID: "123456789012"},
		account: "123456789012",
		regions: map[string]string{"default": "us-east-1", "recall-setup": "us-west-2", "recall-run": "us-west-2"}}
	if err := os.WriteFile(os.Getenv("AWS_CONFIG_FILE"), []byte(awsConfigFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	h.admin = &fakeS3Admin{log: &h.log}
	oldGOOS := initGOOS
	t.Cleanup(func() { initGOOS = oldGOOS })
	initGOOS = "linux"
	initAWSConfig = func(ctx context.Context, profile string) (aws.Config, error) {
		h.profiles = append(h.profiles, profile)
		if h.loadErr != nil {
			return aws.Config{}, h.loadErr
		}
		creds := h.creds
		return aws.Config{Region: h.regions[profile],
			ConfigSources: []interface{}{h.shared(profile)},
			Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				h.retrieved++
				return creds, h.credErr
			})}, nil
	}
	initS3Admin = func(aws.Config, string) s3setup.S3Admin { return h.admin }
	storeOpen = func(ctx context.Context, s config.StoreSettings) (store.Store, error) {
		if s.Kind != "s3" {
			return store.Open(ctx, s)
		}
		if s.S3.Bucket != testBucket || s.S3.Region != "us-west-2" {
			return nil, errors.New("opened the store with " + s.S3.Profile + " " + s.S3.Bucket + " " + s.S3.Region)
		}
		var creds error
		if h.runCreds != nil {
			creds = store.CredsError(s.S3.Profile, h.runCreds)
		}
		return recordingStore{Mem: h.mem, log: &h.log, creds: creds, deny: func(op, key string) bool { return h.deny != nil && h.deny(op, key) }}, nil
	}
	return h
}

// shared is the profile's config: static keys and aws_account_id when
// account is set, else nothing that names the account.
func (h *s3Init) shared(profile string) awsconfig.SharedConfig {
	sc := awsconfig.SharedConfig{Profile: profile}
	if h.account != "" {
		sc.Credentials = aws.Credentials{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "x", AccountID: h.account}
	}
	return sc
}

// calls are the logged calls that match one of the prefixes.
func (h *s3Init) calls(prefixes ...string) []string {
	var out []string
	for _, l := range h.log {
		for _, p := range prefixes {
			if strings.HasPrefix(l, p) {
				out = append(out, l)
				break
			}
		}
	}
	return out
}

// s3Reads is the reads line every s3 call list ends with.
const s3Reads = "reads, with the run profile recall-run: ListObjectsV2 on claude/ and GetObject on learn/reducer and learn/proposer, then ListObjectsV2, GetObject, and HeadObject under ledger/ and analysis/, to sync the rule ledger and skip stored work"

// Without "propose now" the first machine lists no upload or ledger write.
func TestInitS3CallsWithoutProposeNow(t *testing.T) {
	h := newS3Init(t, vetSessions)
	_, out, _ := h.runInitCode(t, true, "2"+enter+"3"+enter+"2"+enter+enter+enter+enter+"2"+enter, "--dry-run")
	if !strings.Contains(out, "  8. DeleteObject on each analysis/reviews/ object the rule ledger has folded in, as the proposing machine, with the run profile recall-run\n  9. "+s3Reads+"\n") ||
		strings.Contains(out, "PutIfAbsent under analysis/") || strings.Contains(out, "ledger/<timestamp>") {
		t.Errorf("output:\n%s", out)
	}
}

// s3EndpointKeys are s3FirstKeys without the setup profile, which an
// endpoint store never asks.
const s3EndpointKeys = "2" + enter + "3" + enter + enter + enter + enter + enter + enter

// Keys for the first machine: proposes with others joining, recall-run
// runs, recall-setup creates, branch review, timer, 30 days, now, yes.
const s3FirstKeys = "2" + enter + "3" + enter + "2" + enter + enter + enter + enter + enter + enter

// The first machine makes exactly HeadBucket, CreateBucket in the
// namespace with no ownership header, PutBucketPolicy, then the run
// profile's test put and delete; then it writes the four store keys,
// claims the store, observes, uploads, proposes, and prints the join command.
func TestInitS3FirstMachine(t *testing.T) {
	h := newS3Init(t, vetSessions)
	out := h.runInit(t, s3FirstKeys)
	t.Log(out)
	admin := strings.Join(h.calls("HeadBucket", "CreateBucket", "PutBucketPolicy", "Put ", "Delete "), "\n")
	want := strings.Join([]string{"HeadBucket " + testBucket, "CreateBucket " + testBucket, "PutBucketPolicy " + testBucket,
		"Put learn/write-check/laptop-a", "Delete learn/write-check/laptop-a"}, "\n")
	if !strings.HasPrefix(admin, want) {
		t.Errorf("calls:\n%s\nwant first:\n%s", admin, want)
	}
	if n := len(h.calls("HeadBucket", "CreateBucket", "PutBucketPolicy")); n != 3 {
		t.Errorf("%d bucket calls", n)
	}
	if c := h.admin.create; c.BucketNamespace != types.BucketNamespaceAccountRegional || c.ObjectOwnership != "" {
		t.Errorf("create = %+v", c)
	}
	var got policy.Policy
	if err := json.Unmarshal([]byte(h.admin.policy), &got); err != nil {
		t.Fatal(err)
	}
	if want := s3setup.HTTPSOnlyPolicy(testBucket, "us-west-2"); !want.Equal(&got) {
		t.Errorf("policy = %s", h.admin.policy)
	}
	// The setup profile resolves the account and region, and isn't written.
	if strings.Join(h.profiles, ",") != "recall-setup" {
		t.Errorf("loaded profiles %v", h.profiles)
	}
	s := setKeys(t, h.home)
	if s.Store.Kind != "s3" || s.Store.S3.Profile != "recall-run" || s.Store.S3.Region != "us-west-2" || s.Store.S3.Bucket != testBucket {
		t.Errorf("store = %+v", s.Store)
	}
	drop, _ := os.ReadFile(filepath.Join(h.home, ".config", "recall", "config.d", config.SetFile))
	if strings.Contains(string(drop), "recall-setup") {
		t.Errorf("wrote the setup profile:\n%s", drop)
	}
	if claim, _ := loop.ReadClaim(context.Background(), h.mem); claim != "laptop-a" {
		t.Errorf("claim = %q", claim)
	}
	// The test write comes before every upload, and uploads before the propose reads the ledger.
	idx := func(prefix string) int {
		for i, l := range h.log {
			if strings.HasPrefix(l, prefix) {
				return i
			}
		}
		return -1
	}
	del, up := idx("Delete learn/write-check/"), idx("PutIfAbsent analysis/")
	if del < 0 || up < del {
		t.Errorf("write check at %d, first upload at %d:\n%s", del, up, strings.Join(h.log, "\n"))
	}
	lastUp := -1
	for i, l := range h.log {
		if strings.HasPrefix(l, "PutIfAbsent analysis/") {
			lastUp = i
		}
	}
	if pub := idx("PutIfAbsent ledger/"); pub < lastUp {
		t.Errorf("ledger published at %d, before the last upload at %d", pub, lastUp)
	}
	for _, want := range []string{
		"Which AWS profile runs recall on every machine?",
		"Which AWS profile creates the bucket?",
		"The store is the bucket " + testBucket + " in us-west-2",
		"The setup profile needs at least this IAM policy",
		"The run profile needs this one, on every machine:",
		"S3 keeps every object: recall sets no lifecycle rule",
		"AWS calls, after you confirm:\n" +
			"  1. retrieve the setup profile recall-setup's credentials, to check they work: for a role_arn profile that is sts:AssumeRole, for SSO a token call, and for credential_process the process runs\n" +
			"  2. HeadBucket " + testBucket + ", to see whether it exists, with the setup profile recall-setup\n" +
			"  3. CreateBucket " + testBucket + " in us-west-2, in the account regional namespace, when it doesn't, with the setup profile recall-setup\n" +
			"  4. PutBucketPolicy on " + testBucket + ", only when this run created it: deny every request not made over HTTPS, with the setup profile recall-setup\n" +
			"  5. retrieve the run profile recall-run's credentials, to check they work\n" +
			"  6. PutObject then DeleteObject learn/write-check/laptop-a, with the run profile recall-run\n" +
			"  7. GetObject learn/reducer and learn/proposer, then PutIfAbsent both naming this machine when no machine has claimed the store, with the run profile recall-run\n" +
			"  8. DeleteObject on each analysis/reviews/ object the rule ledger has folded in, as the proposing machine, with the run profile recall-run\n" +
			"  9. PutIfAbsent under analysis/: the observations and rule hits the backfill makes, then PutIfAbsent ledger/<timestamp>Z.json as it proposes, with the run profile recall-run\n" +
			"  10. " + s3Reads + "\n\nGood to go? [Y/n] ",
		"unless another machine claimed it first; init reads the claim from s3://" + testBucket + "/learn/reducer and s3://" + testBucket + "/learn/proposer once you confirm",
		"bucket: created s3://" + testBucket + " in us-west-2, with the HTTPS-only policy",
		"bucket: the run profile recall-run wrote and deleted learn/write-check/laptop-a",
		"apply: 1 change(s) for review",
		"On each other machine, run this and choose the run profile recall-run when init asks:\n       recall init --join s3://" + testBucket + "\n",
		"if init creates s3://" + testBucket + ", it stays until you delete it: `aws s3api delete-bucket --bucket " + testBucket + " --region us-west-2`, once it is empty",
		"bucket: created s3://" + testBucket + " in us-west-2, with the HTTPS-only policy; `aws s3api delete-bucket --bucket " + testBucket + " --region us-west-2` deletes it once it is empty",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q", want)
		}
	}
	if strings.Contains(out, "GetCallerIdentity") || h.retrieved != 1 {
		t.Errorf("init retrieved credentials %d times", h.retrieved)
	}
}

// A no at "Good to go?" makes no AWS call and retrieves no credentials.
func TestInitS3NoMakesNoCall(t *testing.T) {
	h := newS3Init(t, nil)
	before := snapshot(t, h.home)
	out := h.runInit(t, "2"+enter+"3"+enter+"2"+enter+enter+enter+enter+enter+"n"+enter)
	if !strings.Contains(out, "init: nothing changed") || len(h.log) != 0 || h.retrieved != 0 {
		t.Errorf("calls %v, retrieved %d:\n%s", h.log, h.retrieved, out)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("wrote %v", got)
	}
}

// An account the config doesn't name is read from the credentials only
// after the confirmation, which the summary says, and never on --dry-run.
func TestInitS3AccountAfterConfirm(t *testing.T) {
	h := newS3Init(t, nil)
	h.account = ""
	keys := "2" + enter + "3" + enter + "2" + enter + enter + enter + enter + enter
	out := h.runInit(t, keys, "--dry-run")
	if h.retrieved != 0 || len(h.log) != 0 {
		t.Errorf("dry run retrieved %d, called %v", h.retrieved, h.log)
	}
	for _, want := range []string{"The store is the bucket chat-archive-<account>-us-west-2-an in us-west-2",
		"1. retrieve the setup profile recall-setup's credentials to read the account ID", "sts:AssumeRole"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run misses %q:\n%s", want, out)
		}
	}
	out = h.runInit(t, keys+enter+enter)
	if h.retrieved != 1 || !strings.Contains(out, "bucket: the account is in the name: s3://"+testBucket) {
		t.Errorf("retrieved %d:\n%s", h.retrieved, out)
	}
	if s := setKeys(t, h.home); s.Store.S3.Bucket != testBucket {
		t.Errorf("bucket = %q", s.Store.S3.Bucket)
	}
}

// An old-format key ID names no account: after the confirmation init
// stops with the bucket-name fix, and writes nothing.
func TestInitS3OldKeyStops(t *testing.T) {
	h := newS3Init(t, nil)
	h.account, h.creds = "", aws.Credentials{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "x"}
	code, out, _ := h.runInitCode(t, true, "2"+enter+"3"+enter+"2"+enter+enter+enter+enter+enter+enter+enter)
	if code != 1 || !strings.Contains(out, "name the bucket with `recall config set store.s3.bucket <name>`") || len(h.log) != 0 {
		t.Errorf("exit %d, calls %v:\n%s", code, h.log, out)
	}
	if _, err := os.Stat(filepath.Join(h.home, ".config", "recall", "config.d", config.SetFile)); err == nil {
		t.Error("wrote config")
	}
}

// An AWS error's ARN and account ID stay in what init prints, to debug by.
func TestInitS3KeepsARNsInErrors(t *testing.T) {
	h := newS3Init(t, nil)
	h.loadErr = errors.New("failed to load the profile recall-setup: source_profile names arn:aws:sts::111122223333:assumed-role/recall-setup/you is not authorized, account 111122223333")
	_, out, _ := h.runInitCode(t, true, "2"+enter+"3"+enter+"2"+enter)
	if !strings.Contains(out, "arn:aws:sts::111122223333:assumed-role/recall-setup/you is not authorized, account 111122223333") {
		t.Errorf("output:\n%s", out)
	}
}

// A bucket name in the namespace form carries its region, which wins over
// the profile's, and init says so; joining does the same.
func TestInitS3RegionFromBucketName(t *testing.T) {
	h := newS3Init(t, nil)
	writeConfig(t, h.home, "[store.s3]\nbucket = \""+testBucket+"\"\n")
	out := h.runInit(t, "2"+enter+"3"+enter+"1"+enter+enter+enter+enter+enter+enter)
	if !strings.Contains(out, "The bucket "+testBucket+" is in us-west-2 by its name, so init uses us-west-2, not us-east-1.") {
		t.Errorf("output:\n%s", out)
	}
	if s := setKeys(t, h.home); s.Store.S3.Region != "us-west-2" || s.Store.S3.Bucket != testBucket {
		t.Errorf("store = %+v", s.Store.S3)
	}

	j := newS3Init(t, nil)
	j.joinStore(t)
	out = j.runInit(t, enter+enter+"5"+enter+enter, "--join", "s3://"+testBucket)
	if !strings.Contains(out, "is in us-west-2 by its name, so init uses us-west-2, not us-east-1.") {
		t.Errorf("join output:\n%s", out)
	}
	if s := setKeys(t, j.home); s.Store.S3.Region != "us-west-2" {
		t.Errorf("join region = %q", s.Store.S3.Region)
	}
}

// A rerun on a bucket another machine claimed leaves the bucket's policy
// alone, prints the policy to merge, writes no review or repo key, and
// says who proposes.
func TestInitS3RerunClaimedElsewhere(t *testing.T) {
	h := newS3Init(t, vetSessions)
	h.admin.exists = true
	h.mem.Put(context.Background(), store.ReducerKey, strings.NewReader("laptop-b\n"))
	out := h.runInit(t, "2"+enter+"3"+enter+"2"+enter+enter+enter+enter+enter+enter)
	if got := strings.Join(h.calls("HeadBucket", "CreateBucket", "PutBucketPolicy"), ","); got != "HeadBucket "+testBucket {
		t.Errorf("bucket calls = %s", got)
	}
	for _, want := range []string{"exists, so init leaves its policy as it is; to deny requests not made over HTTPS, merge this into it:",
		`"aws:SecureTransport": "false"`,
		"claim: laptop-b is this store's proposing machine, so this machine archives and observes only"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	drop, _ := os.ReadFile(filepath.Join(h.home, ".config", "recall", "config.d", config.SetFile))
	if strings.Contains(string(drop), "review") || strings.Contains(string(drop), "repos") || !strings.Contains(string(drop), "bucket = ") {
		t.Errorf("drop-in:\n%s", drop)
	}
	if claim, _ := loop.ReadClaim(context.Background(), h.mem); claim != "laptop-b" {
		t.Errorf("claim = %q", claim)
	}
	if strings.Contains(out, "apply:") {
		t.Errorf("proposed on a machine that doesn't hold the claim:\n%s", out)
	}
}

// A claim found after the summary keeps the timer the summary showed,
// though this machine's own job runs every step a non-proposer needs.
func TestInitS3ClaimedElsewhereKeepsConfirmedTimer(t *testing.T) {
	h := newS3Init(t, vetSessions)
	h.admin.exists = true
	writeConfig(t, h.home, "[recur.jobs.weekly]\nschedule = \"0 9 * * 1\"\ncommand = \"recall archive; recall observe\"\n")
	h.mem.Put(context.Background(), store.ReducerKey, strings.NewReader("laptop-b\n"))
	out := h.runInit(t, "2"+enter+"3"+enter+"2"+enter+enter+enter+enter+enter+enter)
	s := setKeys(t, h.home)
	if _, on := s.Recur.Jobs[config.SyncJob]; !on {
		t.Errorf("the confirmed timer isn't on: %v\n%s", s.Recur.Jobs, out)
	}
	if _, on := s.Recur.Jobs["weekly"]; on {
		t.Errorf("the job the timer replaces is still on:\n%s", out)
	}
}

// --dry-run prints the calls and makes none.
func TestInitS3DryRun(t *testing.T) {
	h := newS3Init(t, vetSessions)
	before := snapshot(t, h.home)
	out := h.runInit(t, "2"+enter+"3"+enter+"2"+enter+enter+enter+enter+enter, "--dry-run")
	if len(h.log) != 0 || h.retrieved != 0 {
		t.Errorf("dry run called %v, retrieved %d", h.log, h.retrieved)
	}
	if !strings.Contains(out, "  2. HeadBucket "+testBucket+", to see whether it exists, with the setup profile recall-setup\n  3. CreateBucket "+testBucket+
		" in us-west-2, in the account regional namespace, when it doesn't, with the setup profile recall-setup\n") {
		t.Errorf("dry run calls:\n%s", out)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("dry run wrote %v", got)
	}
}

// A refused test write leaves the bucket, writes no key, names the grant,
// observes and reports anyway, and proposes nothing; once the grant is in,
// init again claims the store and the next sync uploads and proposes.
func TestInitS3WriteDenied(t *testing.T) {
	h := newS3Init(t, vetSessions)
	h.deny = func(op, key string) bool { return true }
	code, out, errText := h.runInitCode(t, true, s3FirstKeys)
	t.Log(out, errText)
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !h.admin.exists {
		t.Error("no bucket")
	}
	if _, err := os.Stat(filepath.Join(h.home, ".config", "recall", "config.d", config.SetFile)); err == nil {
		t.Error("wrote a config key")
	}
	for _, want := range []string{
		"writing learn/write-check/laptop-a was refused; the run profile needs s3:PutObject on arn:aws:s3:::" + testBucket + "/learn/write-check/*",
		"The bucket s3://" + testBucket + " stays as init created it, with its HTTPS-only policy.",
		"No config was written and no claim was taken.",
		"observations wait in ~/.local/state/recall/pending",
		"backfill: observing 6 session(s)",
		"`recall report` shows this again any time.",
		"run `recall init` again",
		"The first `recall sync` after that uploads what waits here and proposes",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q", want)
		}
	}
	if strings.Contains(out, "propose:") || strings.Contains(out, "apply:") {
		t.Errorf("proposed:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(hookStateDir(&archiveEnv{home: h.home}), "hook-learn.stamp")); err == nil {
		t.Error("wrote the propose stamp")
	}
	if tab, _ := os.ReadFile(h.tab); strings.Contains(string(tab), "recall-sync") {
		t.Error("installed the timer")
	}
	waiting, _ := store.Waiting(config.PendingDir(h.home), config.UploadedDir(h.home))
	if waiting == 0 {
		t.Fatal("nothing waits to upload")
	}

	// The grant: init again finds the bucket, claims it, and observes nothing now.
	h.deny, h.log = nil, nil
	h.runInit(t, "2"+enter+"3"+enter+"2"+enter+enter+enter+"5"+enter+enter)
	if got := strings.Join(h.calls("HeadBucket", "CreateBucket", "PutBucketPolicy"), ","); got != "HeadBucket "+testBucket {
		t.Errorf("rerun bucket calls = %s", got)
	}
	if claim, _ := loop.ReadClaim(context.Background(), h.mem); claim != "laptop-a" {
		t.Errorf("rerun claim = %q", claim)
	}
	env, err := initEnv()
	if err != nil {
		t.Fatal(err)
	}
	syncOut := captureStdout(t, func() { runSync(context.Background(), env, syncOpts{}, execSource) })
	if keys, _ := h.mem.List(context.Background(), "analysis/"); len(keys) == 0 {
		t.Errorf("sync uploaded nothing:\n%s", syncOut)
	}
	if !strings.Contains(syncOut, "apply: 1 change(s) for review") {
		t.Errorf("sync didn't propose:\n%s", syncOut)
	}
}

// A refused CreateBucket names its grant and writes nothing.
func TestInitS3CreateDenied(t *testing.T) {
	h := newS3Init(t, nil)
	h.admin.deny = "CreateBucket"
	code, out, _ := h.runInitCode(t, true, "2"+enter+"3"+enter+"2"+enter+enter+enter+enter+enter+enter)
	if code != 1 || !strings.Contains(out, "CreateBucket was refused; the setup profile needs s3:CreateBucket on arn:aws:s3:::"+testBucket) ||
		!strings.Contains(out, "No bucket was created.") || !strings.Contains(out, "No config was written and no claim was taken.") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	if len(h.calls("Put ")) != 0 {
		t.Errorf("wrote after a refused create: %v", h.log)
	}
}

// A refused PutBucketPolicy after CreateBucket says the bucket exists
// without its policy, names the grant, and gives the command that applies
// it; a rerun finds the bucket, prints the statement to merge, and puts no policy.
func TestInitS3PolicyDeniedThenRerun(t *testing.T) {
	h := newS3Init(t, nil)
	h.admin.deny = "PutBucketPolicy"
	code, out, _ := h.runInitCode(t, true, s3FirstKeys)
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{
		"PutBucketPolicy was refused; the setup profile needs s3:PutBucketPolicy on arn:aws:s3:::" + testBucket,
		"The bucket s3://" + testBucket + " exists, and its HTTPS-only policy wasn't applied. Apply it with a profile that has s3:PutBucketPolicy:\n" +
			"  aws s3api put-bucket-policy --bucket " + testBucket + " --region us-west-2 --policy '{",
		`"aws:SecureTransport":"false"`,
		"No config was written and no claim was taken.",
		"Then run `recall init` again to finish: it finds the bucket and only prints the HTTPS-only statement, and never puts a policy.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "needs s3:PutBucketPolicy"); n != 1 {
		t.Errorf("named the grant %d times:\n%s", n, out)
	}
	for _, not := range []string{"--profile recall-setup --policy", "Once the profile has that grant"} {
		if strings.Contains(out, not) {
			t.Errorf("output has %q:\n%s", not, out)
		}
	}
	if strings.Contains(out, "No bucket was created") {
		t.Errorf("said no bucket was created:\n%s", out)
	}
	if !h.admin.exists || h.admin.policy != "" {
		t.Fatalf("exists %v, policy %q", h.admin.exists, h.admin.policy)
	}

	h.admin.deny, h.log = "", nil
	out = h.runInit(t, s3FirstKeys)
	if got := strings.Join(h.calls("HeadBucket", "CreateBucket", "PutBucketPolicy"), ","); got != "HeadBucket "+testBucket {
		t.Errorf("rerun bucket calls = %s", got)
	}
	if !strings.Contains(out, "exists, so init leaves its policy as it is; to deny requests not made over HTTPS, merge this into it:") {
		t.Errorf("rerun output:\n%s", out)
	}
}

// A profile with no region stops before any AWS call.
func TestInitS3NoAccountNoRegion(t *testing.T) {
	h := newS3Init(t, nil)
	code, out, _ := h.runInitCode(t, true, "2"+enter+"4"+enter+"4"+enter)
	if code != 1 || !strings.Contains(out, "the AWS profile noregion names no region") || len(h.log) != 0 {
		t.Errorf("no region: exit %d, calls %v:\n%s", code, h.log, out)
	}
}

// With store.s3.endpoint set, init makes no bucket call and says the
// settings are the owner's.
func TestInitS3Endpoint(t *testing.T) {
	h := newS3Init(t, nil)
	writeConfig(t, h.home, "[store.s3]\nendpoint = \"https://s3.example.com\"\nbucket = \""+testBucket+"\"\n")
	out := h.runInit(t, s3EndpointKeys)
	if n := len(h.calls("HeadBucket", "CreateBucket", "PutBucketPolicy")); n != 0 {
		t.Errorf("%d bucket calls", n)
	}
	if s := setKeys(t, h.home); s.Store.Kind != "s3" || s.Store.S3.Profile != "recall-run" || s.Store.S3.Region != "us-west-2" || s.Store.S3.Bucket != testBucket {
		t.Errorf("store keys in %s = %+v", config.SetFile, s.Store)
	}
	if !strings.Contains(out, "store.s3.endpoint is set, so init creates no bucket and sets no policy") || !strings.Contains(out, "yours to apply") ||
		!strings.Contains(out, "The run profile needs this one, on every machine:") {
		t.Errorf("output:\n%s", out)
	}
	for _, not := range []string{"Which AWS profile creates the bucket?", "The setup profile needs", "setup profile"} {
		if strings.Contains(out, not) {
			t.Errorf("output has %q:\n%s", not, out)
		}
	}
	if strings.Join(h.profiles, ",") != "recall-run" {
		t.Errorf("loaded profiles %v", h.profiles)
	}
	if got := strings.Join(h.calls("Put ", "Delete "), ","); got != "Put learn/write-check/laptop-a,Delete learn/write-check/laptop-a" {
		t.Errorf("write check = %s", got)
	}
}

// The undo names delete-bucket only for a bucket init may create: never
// with store.s3.endpoint; a configured bucket gets the conditional line,
// and no delete once HeadBucket finds it.
func TestInitS3UndoDeletesOnlyItsBucket(t *testing.T) {
	h := newS3Init(t, nil)
	writeConfig(t, h.home, "[store.s3]\nendpoint = \"https://s3.example.com\"\nbucket = \""+testBucket+"\"\n")
	if out := h.runInit(t, s3EndpointKeys); strings.Contains(out, "delete-bucket") {
		t.Errorf("endpoint:\n%s", out)
	}
	h = newS3Init(t, nil)
	h.admin.exists = true
	writeConfig(t, h.home, "[store.s3]\nbucket = \""+testBucket+"\"\n")
	out := h.runInit(t, s3FirstKeys)
	if !strings.Contains(out, "if init creates s3://"+testBucket+", it stays until you delete it: `aws s3api delete-bucket --bucket "+testBucket+" --region us-west-2`") ||
		strings.Contains(out, "deletes it once it is empty") {
		t.Errorf("an existing configured bucket:\n%s", out)
	}
}

// The profile list is the config file's profile headers.
func TestAWSProfiles(t *testing.T) {
	newS3Init(t, nil)
	got, err := awsProfiles(t.TempDir())
	if err != nil || strings.Join(got, ",") != "default,recall-setup,recall-run,noregion" {
		t.Errorf("profiles = %v, %v", got, err)
	}
}

// joinStore seeds the bucket a second machine joins.
func (h *s3Init) joinStore(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	h.mem.Put(ctx, "claude/laptop-a/2026/W40.tar.zst", strings.NewReader("x"))
	h.mem.Put(ctx, store.ReducerKey, strings.NewReader("laptop-a\n"))
	h.initHome.home = h.home
}

// Joining reads who uses the store, says so, asks only the run profile,
// the timer, and the backfill, writes no review or repos, never takes the
// claim, and on macOS writes host.
func TestInitJoin(t *testing.T) {
	h := newS3Init(t, vetSessions)
	h.joinStore(t)
	initGOOS = "darwin"
	oldEnv := initEnv
	initEnv = func() (*archiveEnv, error) {
		env, err := oldEnv()
		if err == nil {
			env.settings.Host = "laptop-b"
		}
		return env, err
	}
	out := h.runInit(t, "3"+enter+enter+"5"+enter+enter, "--join", "s3://"+testBucket)
	t.Log(out)
	for _, want := range []string{
		"Found a recall store used by laptop-a, which writes proposals. This machine will archive and observe.",
		"host pins the short hostname, which macOS changes after a name clash on the network",
		"Which AWS profile runs recall on this machine?",
		"Run automatically?",
		"See results now?",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q", want)
		}
	}
	for _, not := range []string{"Will this machine write proposals?", "How do you want to review", "Which AWS profile creates the bucket?", "Send proposals now"} {
		if strings.Contains(out, not) {
			t.Errorf("join asked %q", not)
		}
	}
	drop, _ := os.ReadFile(filepath.Join(h.home, ".config", "recall", "config.d", config.SetFile))
	for _, want := range []string{`host = 'laptop-b'`, `kind = 's3'`, `profile = 'recall-run'`, `bucket = '` + testBucket + `'`, `region = 'us-west-2'`} {
		if !strings.Contains(string(drop), want) {
			t.Errorf("drop-in misses %s:\n%s", want, drop)
		}
	}
	if strings.Contains(string(drop), "review") || strings.Contains(string(drop), "repos") {
		t.Errorf("join wrote review or repos:\n%s", drop)
	}
	if claim, _ := loop.ReadClaim(context.Background(), h.mem); claim != "laptop-a" {
		t.Errorf("claim = %q", claim)
	}
	for _, l := range h.log {
		if strings.HasPrefix(l, "Put") && strings.Contains(l, store.ReducerKey) {
			t.Errorf("join wrote the claim: %s", l)
		}
	}
	if len(h.calls("HeadBucket", "CreateBucket", "PutBucketPolicy")) != 0 {
		t.Errorf("join called the bucket admin: %v", h.log)
	}
}

// With no terminal, --join runs, installs the timer, and observes nothing.
func TestInitJoinNoTerminal(t *testing.T) {
	h := newS3Init(t, vetSessions)
	h.joinStore(t)
	writeConfig(t, h.home, "[store.s3]\nprofile = \"recall-run\"\n")
	code, out, errText := h.runInitCode(t, false, "", "--join", "s3://"+testBucket)
	if code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, out, errText)
	}
	if strings.Join(h.profiles, ",") != "recall-run" {
		t.Errorf("loaded profiles %v, want the configured one", h.profiles)
	}
	if tab, _ := os.ReadFile(h.tab); !strings.Contains(string(tab), "recur run recall-sync") {
		t.Errorf("no timer:\n%s", out)
	}
	if h.runner.maps != 0 {
		t.Errorf("observed %d sessions with no one at the terminal", h.runner.maps)
	}
}

// With no terminal and no configured profile, --join uses the default
// credential chain; init takes no --profile flag.
func TestInitJoinNoTerminalDefaultChain(t *testing.T) {
	h := newS3Init(t, vetSessions)
	h.joinStore(t)
	code, out, errText := h.runInitCode(t, false, "", "--join", "s3://"+testBucket)
	if code != 0 || strings.Join(h.profiles, ",") != "" || len(h.profiles) != 1 {
		t.Errorf("exit %d, loaded %q:\n%s%s", code, h.profiles, out, errText)
	}
	if code, _, errText := h.runInitCode(t, false, "", "--join", "s3://"+testBucket, "--profile", "recall-run"); code != 2 || !strings.Contains(errText, "profile") {
		t.Errorf("--profile: exit %d:\n%s", code, errText)
	}
}

// The interactive join answer finds the bucket from the run profile.
func TestInitJoinAnswer(t *testing.T) {
	h := newS3Init(t, nil)
	h.joinStore(t)
	h.initHome.home = h.home
	out := h.runInit(t, "3"+enter+"3"+enter+enter+"5"+enter+enter)
	if !strings.Contains(out, "Found a recall store used by laptop-a, which writes proposals.") {
		t.Errorf("output:\n%s", out)
	}
	if s := setKeys(t, h.home); s.Store.S3.Bucket != testBucket {
		t.Errorf("bucket = %q", s.Store.S3.Bucket)
	}
}

// A join whose bucket doesn't answer stops and writes nothing.
func TestInitJoinMissingBucket(t *testing.T) {
	h := newS3Init(t, nil)
	h.deny = func(op, key string) bool { return op == "List" }
	before := snapshot(t, h.home)
	code, out, _ := h.runInitCode(t, true, "3"+enter+enter+"5"+enter+enter, "--join", "s3://"+testBucket)
	if code != 1 || !strings.Contains(out, "didn't list with the profile recall-run") || !strings.Contains(out, "; nothing changed.") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	if got := changed(before, snapshot(t, h.home)); len(got) != 0 {
		t.Errorf("wrote %v", got)
	}
}

// A local-only init loads no AWS config and makes no AWS call.
func TestInitLocalMakesNoAWSCall(t *testing.T) {
	h := newS3Init(t, nil)
	h.runInit(t, freshDefaults)
	if len(h.profiles) != 0 || len(h.log) != 0 {
		t.Errorf("loaded %v, called %v", h.profiles, h.log)
	}
}

// The printed run policy names every agent init turns on: kiro, found on
// disk, joins claude.
func TestInitS3PolicyNamesDetectedAgents(t *testing.T) {
	h := newS3Init(t, nil)
	if err := os.MkdirAll(config.DefaultSource(config.HarnessKiro, h.home), 0o755); err != nil {
		t.Fatal(err)
	}
	out := h.runInit(t, "2"+enter+"3"+enter+"2"+enter+enter+enter+enter+enter+enter, "--dry-run")
	if !strings.Contains(out, `"arn:aws:s3:::`+testBucket+`/kiro/*"`) || !strings.Contains(out, `"arn:aws:s3:::`+testBucket+`/claude/*"`) {
		t.Errorf("the run policy misses an agent:\n%s", out)
	}
}

// The policies follow the plan after --advanced: an agent it turns off
// leaves them, and one it turns on joins them.
func TestS3PoliciesFollowThePlan(t *testing.T) {
	for name, tc := range map[string]struct {
		toml string
		kiro bool
	}{
		"kiro off": {"[harness.kiro]\nenabled = false\n", false},
		"kiro on":  {"[harness.kiro]\nenabled = true\n", true},
	} {
		c := loadText(t, tc.toml)
		after, err := c.Settings(t.TempDir(), "laptop-a")
		if err != nil {
			t.Fatal(err)
		}
		for _, join := range []bool{false, true} {
			p := &s3Setup{join: join, bucket: testBucket, run: "recall-run"}
			out := captureStdout(t, func() {
				if err := p.printPolicies(after); err != nil {
					t.Error(err)
				}
			})
			if got := strings.Contains(out, "/kiro/*"); got != tc.kiro {
				t.Errorf("%s, join %v: kiro in the policy = %v:\n%s", name, join, got, out)
			}
			if join && !strings.Contains(out, "must include each of their prefixes") {
				t.Errorf("join doesn't say the run policy must include them:\n%s", out)
			}
		}
	}
}

// A profile and region set before init yield to the ones init set up with,
// and the join command names the profile that passed the write check.
func TestInitS3PresetProfileAndRegion(t *testing.T) {
	h := newS3Init(t, nil)
	writeConfig(t, h.home, "[store.s3]\nprofile = \"old\"\nregion = \"us-east-2\"\nbucket = \""+testBucket+"\"\n")
	out := h.runInit(t, "2"+enter+"3"+enter+"2"+enter+enter+enter+enter+enter+enter)
	s := setKeys(t, h.home)
	if s.Store.S3.Profile != "recall-run" || s.Store.S3.Region != "us-west-2" {
		t.Errorf("store = %+v", s.Store.S3)
	}
	for _, want := range []string{"is in us-west-2 by its name, so init uses us-west-2, not us-east-2",
		"choose the run profile recall-run when init asks:\n       recall init --join s3://" + testBucket + "\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
}

// After a refused write check the backfill observes and reports with no
// further bucket call, also when the account resolved after the confirmation.
func TestInitS3RefusedThenLocalOnly(t *testing.T) {
	for _, deferred := range []bool{false, true} {
		h := newS3Init(t, vetSessions)
		if deferred {
			h.account = ""
		}
		h.deny = func(op, key string) bool { return op == "Put" && strings.HasPrefix(key, "learn/write-check/") }
		code, out, _ := h.runInitCode(t, true, s3FirstKeys)
		if code != 1 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		i := -1
		for j, l := range h.log {
			if strings.HasPrefix(l, "Put learn/write-check/") {
				i = j
			}
		}
		if i < 0 || i != len(h.log)-1 {
			t.Errorf("deferred %v: calls after the refused write: %v", deferred, h.log[i+1:])
		}
		for _, want := range []string{"observes and reports on this machine only; it makes no further call to the bucket",
			"backfill: observing 6 session(s)", "`recall report` shows this again any time."} {
			if !strings.Contains(out, want) {
				t.Errorf("deferred %v: output misses %q:\n%s", deferred, want, out)
			}
		}
		if _, rest, _ := strings.Cut(out, "Good to go?"); strings.Contains(rest, "<account>") {
			t.Errorf("deferred %v: named the placeholder bucket:\n%s", deferred, out)
		}
	}
}

// --join --dry-run makes no AWS call and says what it would read.
func TestInitJoinDryRun(t *testing.T) {
	h := newS3Init(t, nil)
	h.joinStore(t)
	writeConfig(t, h.home, "[store.s3]\nprofile = \"recall-run\"\n")
	out := h.dryRun(t, "--join", "s3://"+testBucket)
	if len(h.log) != 0 || h.retrieved != 0 {
		t.Errorf("calls %v, retrieved %d", h.log, h.retrieved)
	}
	if !strings.Contains(out, "AWS calls, after you confirm:\n  1. retrieve the run profile recall-run's credentials, to check they work\n  2. ListObjectsV2 claude/, and GetObject learn/reducer and learn/proposer, with the run profile recall-run: which machines archive to s3://"+testBucket+" and which proposes\n") ||
		!strings.Contains(out, "init reads which machines archive to the store and which proposes once you confirm") ||
		!strings.Contains(out, "  3. "+s3Reads+"\n") {
		t.Errorf("output:\n%s", out)
	}
	if _, list, _ := strings.Cut(out, "AWS calls, after you confirm:"); strings.Contains(list, "PutIfAbsent") || strings.Contains(list, "DeleteObject") {
		t.Errorf("output:\n%s", out)
	}
	if strings.Contains(out, "delete-bucket") {
		t.Errorf("a joining machine's undo deletes the bucket:\n%s", out)
	}
}

// On macOS the S3 first machine pins host before the claim.
func TestInitS3PinsHostOnMacOS(t *testing.T) {
	h := newS3Init(t, nil)
	initGOOS = "darwin"
	h.runInit(t, "2"+enter+"3"+enter+"2"+enter+enter+enter+enter+enter+enter)
	drop, _ := os.ReadFile(filepath.Join(h.home, ".config", "recall", "config.d", config.SetFile))
	if !strings.Contains(string(drop), "host = 'laptop-a'") {
		t.Errorf("drop-in:\n%s", drop)
	}
	if claim, _ := loop.ReadClaim(context.Background(), h.mem); claim != "laptop-a" {
		t.Errorf("claim = %q", claim)
	}
}

// A join answered no at "Good to go?" makes no AWS call and retrieves no
// credentials; the reads come after the yes.
func TestInitJoinNoMakesNoCall(t *testing.T) {
	h := newS3Init(t, vetSessions)
	h.joinStore(t)
	out := h.runInit(t, "3"+enter+enter+"5"+enter+"n"+enter, "--join", "s3://"+testBucket)
	if len(h.log) != 0 || h.retrieved != 0 || strings.Contains(out, "Found a recall store") {
		t.Errorf("calls %v, retrieved %d:\n%s", h.log, h.retrieved, out)
	}
}

// A join reads the prefixes of the agents its plan turns on.
func TestInitJoinReadsPlannedAgents(t *testing.T) {
	h := newS3Init(t, nil)
	h.joinStore(t)
	if err := os.MkdirAll(config.DefaultSource(config.HarnessKiro, h.home), 0o755); err != nil {
		t.Fatal(err)
	}
	h.runInit(t, "3"+enter+enter+enter+"5"+enter+enter, "--join", "s3://"+testBucket)
	if got := strings.Join(h.calls("List "), ","); !strings.HasPrefix(got, "List claude/,List kiro/,") {
		t.Errorf("lists = %s", got)
	}
}

// --join asks for the run profile, defaulting to a configured
// store.s3.profile.
func TestInitJoinKeepsConfiguredProfile(t *testing.T) {
	h := newS3Init(t, nil)
	h.joinStore(t)
	writeConfig(t, h.home, "[store.s3]\nprofile = \"recall-run\"\n")
	out := h.runInit(t, enter+enter+"5"+enter+enter, "--join", "s3://"+testBucket)
	if !strings.Contains(out, "Which AWS profile runs recall on this machine?") {
		t.Errorf("join didn't ask for the run profile:\n%s", out)
	}
	if s := setKeys(t, h.home); s.Store.S3.Profile != "recall-run" {
		t.Errorf("profile = %q", s.Store.S3.Profile)
	}
	if !strings.Contains(out, "with the run profile recall-run") || strings.Contains(out, "store.s3.profile, ") {
		t.Errorf("output:\n%s", out)
	}
	if strings.Join(h.profiles, ",") != "recall-run" {
		t.Errorf("loaded %v", h.profiles)
	}
}

// The join command names no --profile when the first machine used the
// default credential chain.
func TestInitS3JoinCommandDefaultChain(t *testing.T) {
	h := newS3Init(t, nil)
	if err := os.WriteFile(os.Getenv("AWS_CONFIG_FILE"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.regions[""] = "us-west-2"
	out := h.runInit(t, "2"+enter+enter+enter+enter+enter+enter+enter)
	if !strings.Contains(out, "       recall init --join s3://"+testBucket+"\n") {
		t.Errorf("output:\n%s", out)
	}
}

// --claim on an S3 store keeps a refusal's ARN in what it prints.
func TestInitClaimS3KeepsARNsInErrors(t *testing.T) {
	h := newS3Init(t, nil)
	writeConfig(t, h.home, "[store]\nkind = \"s3\"\n[store.s3]\nprofile = \"recall-run\"\nregion = \"us-west-2\"\nbucket = \""+testBucket+"\"\n")
	old := denyMessage
	t.Cleanup(func() { denyMessage = old })
	denyMessage = "User: arn:aws:sts::111122223333:assumed-role/recall-run/you is not authorized to perform: s3:PutObject"
	h.deny = func(op, key string) bool { return op == "Put" }
	code, out, errText := h.runInitCode(t, true, "y"+enter, "--claim")
	all := out + errText
	if code == 0 || !strings.Contains(all, "arn:aws:sts::111122223333:assumed-role/recall-run/you") {
		t.Errorf("exit %d:\n%s", code, all)
	}
}

// A drop-in after init's that sets the bucket or profile overrides what
// init checked: init says which file, takes no claim, and proposes nothing.
func TestInitS3LaterDropInOverrides(t *testing.T) {
	h := newS3Init(t, vetSessions)
	dir := filepath.Join(h.home, ".config", "recall", "config.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "95-later.toml"), []byte("[store.s3]\nprofile = \"other\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, dry, _ := h.runInitCode(t, true, strings.TrimSuffix(s3FirstKeys, enter), "--dry-run")
	if !strings.Contains(dry, `~/.config/recall/config.d/95-later.toml:2 sets store.s3.profile = "other", over the "recall-run" init uses, so this machine takes no claim and proposes nothing, and init writes no review or repo keys`) {
		t.Errorf("the summary doesn't name the override:\n%s", dry)
	}
	if _, list, _ := strings.Cut(dry, "AWS calls, after you confirm:"); strings.Contains(list, "PutIfAbsent") || !strings.Contains(list, "GetObject learn/reducer") {
		t.Errorf("the calls list writes on an overridden store:\n%s", list)
	}
	if _, plan, _ := strings.Cut(dry, "Writes:"); strings.Contains(plan, "learn.review") || strings.Contains(plan, "learn.repos") ||
		!strings.Contains(dry, "init writes no review or repo keys") {
		t.Errorf("the summary plans review or repo keys on an overridden store:\n%s", dry)
	}
	out := h.runInit(t, s3FirstKeys)
	if drop, _ := os.ReadFile(filepath.Join(h.home, ".config", "recall", "config.d", config.SetFile)); strings.Contains(string(drop), "review") || strings.Contains(string(drop), "repos") {
		t.Errorf("wrote review or repo keys on an overridden store:\n%s", drop)
	}
	for _, want := range []string{"overrides what init checked, so init takes no claim and proposes nothing",
		`~/.config/recall/config.d/95-later.toml:2 sets store.s3.profile = "other", over the "recall-run" init used`, "fix that file"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	if claim, _ := loop.ReadClaim(context.Background(), h.mem); claim != "" {
		t.Errorf("claimed: %q", claim)
	}
	if strings.Contains(out, "apply:") {
		t.Errorf("proposed:\n%s", out)
	}
}
