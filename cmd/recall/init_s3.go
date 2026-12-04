package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/harness/adapters"
	"github.com/micahhausler/recall/internal/learn"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/prompt"
	"github.com/micahhausler/recall/internal/state"
	"github.com/micahhausler/recall/internal/store"
	"github.com/micahhausler/recall/internal/store/s3setup"
)

// initAWSConfig loads a profile's AWS config, which reads files and the
// environment and retrieves no credentials, and initS3Admin is the client
// bucket setup calls through; tests swap them.
var (
	initAWSConfig = func(ctx context.Context, profile string) (aws.Config, error) {
		return store.AWSConfig(ctx, config.S3Settings{Profile: profile})
	}
	initS3Admin = func(cfg aws.Config, region string) s3setup.S3Admin {
		return s3.NewFromConfig(cfg, func(o *s3.Options) { o.Region = region })
	}
)

// safeAdmin makes each bucket call's credential_process failure the one
// line naming the setup profile, before store and s3setup classify it.
type safeAdmin struct {
	api     s3setup.S3Admin
	profile string
}

func (a safeAdmin) HeadBucket(ctx context.Context, in *s3.HeadBucketInput, opts ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
	out, err := a.api.HeadBucket(ctx, in, opts...)
	return out, store.Safe(err, a.profile)
}

func (a safeAdmin) CreateBucket(ctx context.Context, in *s3.CreateBucketInput, opts ...func(*s3.Options)) (*s3.CreateBucketOutput, error) {
	out, err := a.api.CreateBucket(ctx, in, opts...)
	return out, store.Safe(err, a.profile)
}

func (a safeAdmin) PutBucketPolicy(ctx context.Context, in *s3.PutBucketPolicyInput, opts ...func(*s3.Options)) (*s3.PutBucketPolicyOutput, error) {
	out, err := a.api.PutBucketPolicy(ctx, in, opts...)
	return out, store.Safe(err, a.profile)
}

// s3Setup is the shared store init sets up or joins.
type s3Setup struct {
	join bool
	// run is the run profile, written as store.s3.profile; setup creates
	// the bucket and is never written. "" is the default credential chain.
	run, setup string
	region     string
	// bucket is "" until resolveAccount reads the account after the
	// confirmation; shown stands in for it until then.
	bucket, shown string
	endpoint      string
	harnesses     []string
	// cfg is the setup profile's config.
	cfg   aws.Config
	admin *s3setup.Bucket
	// created: this run created the bucket; existed: it found one;
	// noPolicy: it created one whose policy was refused.
	created, existed, noPolicy bool
	hosts                      []string
	claim                      string
	// claimed: the claim was read after the confirmation.
	claimed bool
	home    string
}

func (p *s3Setup) answer() *config.S3Answer {
	return &config.S3Answer{Profile: p.run, Region: p.region, Bucket: p.name()}
}

// name is the bucket, or what stands in for it until it resolves.
func (p *s3Setup) name() string {
	if p.bucket != "" {
		return p.bucket
	}
	return p.shown
}

// calls are what init does with AWS after "Good to go?", in order:
// proposes is this machine taking or holding the claim, and proposeNow
// the backfill uploading and proposing.
func (p *s3Setup) calls(host string, proposes, proposeNow bool) []string {
	run := ", with the run profile " + profileName(p.run)
	runCreds := "retrieve the run profile " + profileName(p.run) + "'s credentials, to check they work"
	if p.join {
		var lists []string
		for _, h := range p.harnesses {
			lists = append(lists, "ListObjectsV2 "+h+"/")
		}
		return []string{runCreds, strings.Join(lists, ", ") + ", and GetObject " + claimObjects + run +
			": which machines archive to s3://" + p.bucket + " and which proposes", p.reads()}
	}
	var out []string
	how := ": for a role_arn profile that is sts:AssumeRole, for SSO a token call, and for credential_process the process runs"
	switch {
	case p.bucket == "":
		out = append(out, "retrieve the setup profile "+profileName(p.setup)+"'s credentials to read the account ID, since its config doesn't name one"+how)
	case p.admin != nil:
		out = append(out, "retrieve the setup profile "+profileName(p.setup)+"'s credentials, to check they work"+how)
	}
	if p.admin != nil {
		for _, c := range p.admin.Calls() {
			out = append(out, c+", with the setup profile "+profileName(p.setup))
		}
	}
	out = append(out, runCreds, "PutObject then DeleteObject "+s3setup.WriteCheckKey(host)+run)
	if !proposes {
		return append(out, "GetObject "+claimObjects+", to see which machine proposes"+run, p.reads())
	}
	out = append(out, "GetObject "+claimObjects+", then PutIfAbsent both naming this machine when no machine has claimed the store"+run,
		"DeleteObject on each analysis/reviews/ object the rule ledger has folded in, as the proposing machine"+run)
	if proposeNow {
		out = append(out, "PutIfAbsent under analysis/: the observations and rule hits the backfill makes, then PutIfAbsent ledger/<timestamp>Z.json as it proposes"+run)
	}
	return append(out, p.reads())
}

// reads sums up the reads after the setup.
func (p *s3Setup) reads() string {
	var lists []string
	for _, h := range p.harnesses {
		lists = append(lists, h+"/")
	}
	return "reads, with the run profile " + profileName(p.run) + ": ListObjectsV2 on " + strings.Join(lists, ", ") + " and GetObject on " + claimObjects +
		", then ListObjectsV2, GetObject, and HeadObject under ledger/ and analysis/, to sync the rule ledger and skip stored work"
}

// claimObjects names the claim's objects in the calls init lists.
const claimObjects = store.ReducerKey + " and " + store.ProposerKey

func profileName(p string) string {
	if p == "" {
		return "(the default credential chain)"
	}
	return p
}

// errText is how recall prints any error: s3setup.ErrText, which keeps a
// credential_process's output out.
func errText(err error) string { return s3setup.ErrText(err) }

// sdkErr is an AWS error's last line, with the home directory left out.
func sdkErr(err error, home string) string {
	return scrubStatus(s3setup.SDKLine(err), home)
}

// awsProfiles are the profiles ~/.aws/config, or AWS_CONFIG_FILE, names
// in its section headers, in file order.
func awsProfiles(home string) ([]string, error) {
	path := os.Getenv("AWS_CONFIG_FILE")
	if path == "" {
		path = filepath.Join(home, ".aws", "config")
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(l, "[") || !strings.HasSuffix(l, "]") {
			continue
		}
		name := strings.TrimSpace(l[1 : len(l)-1])
		switch {
		case name == "default":
		case strings.HasPrefix(name, "profile "):
			name = strings.TrimSpace(strings.TrimPrefix(name, "profile "))
		default:
			continue // sso-session, services
		}
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out, sc.Err()
}

// chooseProfile asks for a profile from the list; def names the default.
func chooseProfile(ask *prompt.Prompter, question, help string, profiles []string, def string) (string, error) {
	if len(profiles) == 0 {
		return "", nil
	}
	opts := make([]prompt.Option, len(profiles))
	di := 0
	for i, p := range profiles {
		opts[i] = prompt.Option{Label: p}
		if p == def {
			di = i
		}
	}
	if ask == nil {
		return profiles[di], nil
	}
	i, err := ask.Choose(question, help, opts, di)
	return profiles[i], err
}

// errStop ends init with a message and nothing changed.
type errStop struct{ msg string }

func (e errStop) Error() string { return e.msg }

func stopf(format string, a ...any) error { return errStop{fmt.Sprintf(format, a...)} }

// configured is a string key a config file sets, or "".
func configured(c *config.Config, key string) string {
	v, _ := c.Get(key)
	s, _ := v.(string)
	return s
}

// resolveRegion is the region an account regional namespace bucket name
// carries, else the configured store.s3.region, else the profile's.
func resolveRegion(c *config.Config, cfg aws.Config, profile, bucket string) (string, error) {
	other := configured(c, "store.s3.region")
	if other == "" {
		other = cfg.Region
	}
	if r := namespaceRegion(bucket); r != "" {
		if other != "" && other != r {
			say("\nThe bucket %s is in %s by its name, so init uses %s, not %s.\n", bucket, r, r, other)
		}
		return r, nil
	}
	if other != "" {
		return other, nil
	}
	return "", stopf("the AWS profile %s names no region; set one with `aws configure set region <region> --profile %s`, "+
		"or `recall config set store.s3.region <region>`, then run `recall init` again", profileName(profile), profileName(profile))
}

// accountFix is the message when no source names the account.
func accountFix(profile, region string) string {
	return fmt.Sprintf("init can't tell the AWS account of the profile %s; name the bucket with `recall config set store.s3.bucket <name>`, "+
		"such as chat-archive-<account id>-%s-an, then run `recall init` again", profileName(profile), region)
}

// askS3First asks the first machine's two profiles, names the bucket, and
// prints both policies. It reads config files and the environment and
// makes no AWS call.
func askS3First(ctx context.Context, ask *prompt.Prompter, c *config.Config, env *archiveEnv) (*s3Setup, error) {
	p := &s3Setup{harnesses: env.harnessNames(), endpoint: env.settings.Store.S3.Endpoint, home: env.home}
	profiles, err := awsProfiles(env.home)
	if err != nil {
		return nil, err
	}
	if p.endpoint == "" {
		say("\nSetting up and running need different permissions, so init asks for two AWS profiles from ~/.aws/config.\n")
		if len(profiles) == 0 {
			say("~/.aws/config names no profile, so both use the default credential chain.\n")
		}
	}
	if p.run, err = chooseProfile(ask, "Which AWS profile runs recall on every machine?",
		"Written as store.s3.profile: uploads, reads, and the store's claims.", profiles, orBlank(configured(c, "store.s3.profile"), "default")); err != nil {
		return nil, err
	}
	// An endpoint store gets no bucket setup, so it needs no setup profile.
	p.setup = p.run
	if p.endpoint == "" {
		if p.setup, err = chooseProfile(ask, "Which AWS profile creates the bucket?",
			"Used once, after you confirm, and never written to config.", profiles, p.run); err != nil {
			return nil, err
		}
	}
	if p.cfg, err = initAWSConfig(ctx, p.setup); err != nil {
		return nil, stopf("the AWS profile %s doesn't load: %s", profileName(p.setup), sdkErr(err, env.home))
	}
	p.bucket = configured(c, "store.s3.bucket")
	if p.region, err = resolveRegion(c, p.cfg, p.setup, p.bucket); err != nil {
		return nil, err
	}
	if p.endpoint != "" {
		if p.bucket == "" {
			return nil, stopf("store.s3.endpoint is set, so init creates no bucket; name yours with `recall config set store.s3.bucket <name>`, then run `recall init` again")
		}
		say("\nThe store is the bucket %s at %s. store.s3.endpoint is set, so init creates no bucket and sets no policy: "+
			"blocking public access, encryption, and an HTTPS-only policy are yours to apply there (docs/store.md).\n", p.bucket, p.endpoint)
	} else {
		if p.bucket == "" {
			if account, ok := s3setup.ConfigAccount(p.cfg, p.setup); ok {
				p.bucket = store.NamespacedBucket(account, p.region)
			} else {
				p.shown = store.NamespacedBucket("<account>", p.region)
			}
		}
		p.admin = &s3setup.Bucket{API: safeAdmin{initS3Admin(p.cfg, p.region), p.setup}, Name: p.name(), Region: p.region, Namespaced: store.InNamespace(p.bucket, p.region) || p.bucket == ""}
		say("\nThe store is the bucket %s in %s; `recall config set store.s3.bucket <name>` before init names another.\n", p.name(), p.region)
		if p.bucket == "" {
			say("The profile %s's config doesn't name its account, so init reads it from its credentials after you confirm.\n", profileName(p.setup))
		}
	}
	if p.endpoint == "" {
		say("Init prints the IAM policy each profile needs once it knows which agents it turns on.\n")
	} else {
		say("Init prints the IAM policy the run profile needs once it knows which agents it turns on.\n")
	}
	return p, nil
}

// printPolicies prints the policies for the agents after turns on: both
// on the first machine, and on a joining one the run policy its agents need.
func (p *s3Setup) printPolicies(after *config.Settings) error {
	hs, err := adapters.Enabled(after)
	if err != nil {
		return err
	}
	p.harnesses = p.harnesses[:0]
	for _, h := range hs {
		p.harnesses = append(p.harnesses, h.Name())
	}
	fmt.Println()
	if p.join {
		data, err := json.MarshalIndent(s3setup.RunPolicy(p.name(), p.region, p.harnesses), "", "  ")
		if err != nil {
			return err
		}
		say("The run profile %s needs this policy for the agents on here (%s); the one the first machine attached must include each of their prefixes:\n",
			profileName(p.run), strings.Join(p.harnesses, ", "))
		fmt.Printf("%s\n", data)
		return nil
	}
	if p.admin == nil {
		data, err := json.MarshalIndent(s3setup.RunPolicy(p.name(), p.region, p.harnesses), "", "  ")
		if err != nil {
			return err
		}
		fmt.Printf("The run profile needs this one, on every machine:\n%s\n", data)
		return nil
	}
	if err := s3setup.PrintPolicies(os.Stdout, p.name(), p.region, p.harnesses, stdoutWidth()); err != nil {
		return err
	}
	say("docs/store.md has both, for whoever approves them.\n")
	return nil
}

// resolveAccount retrieves the setup profile's credentials, after the
// confirmation, for an account its config doesn't name.
func (p *s3Setup) resolveAccount(ctx context.Context) error {
	if p.cfg.Credentials == nil {
		return store.CredsError(p.setup, errors.New("no credentials"))
	}
	creds, err := p.cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return store.CredsError(p.setup, err)
	}
	account, ok := s3setup.AccountID(creds)
	if !ok {
		return errors.New(accountFix(p.setup, p.region))
	}
	p.bucket = store.NamespacedBucket(account, p.region)
	p.admin.Name, p.admin.Namespaced = p.bucket, true
	say("bucket: the account is in the name: s3://%s\n", p.bucket)
	return nil
}

// askJoin finds the store a joining machine shares: the bucket from
// --join or the run profile's account, and who uses it. With no terminal
// the run profile is a configured store.s3.profile or the default chain.
func askJoin(ctx context.Context, ask *prompt.Prompter, c *config.Config, env *archiveEnv, bucket string) (*s3Setup, error) {
	p := &s3Setup{join: true, harnesses: env.harnessNames(), endpoint: env.settings.Store.S3.Endpoint, run: configured(c, "store.s3.profile"), home: env.home}
	if ask != nil {
		profiles, err := awsProfiles(env.home)
		if err != nil {
			return nil, err
		}
		if p.run, err = chooseProfile(ask, "Which AWS profile runs recall on this machine?",
			"Written as store.s3.profile; the first machine printed the one to use.", profiles, orBlank(configured(c, "store.s3.profile"), "default")); err != nil {
			return nil, err
		}
	}
	cfg, err := initAWSConfig(ctx, p.run)
	if err != nil {
		return nil, stopf("the AWS profile %s doesn't load: %s", profileName(p.run), sdkErr(err, env.home))
	}
	if set := configured(c, "store.s3.bucket"); set != "" && bucket != "" && set != bucket {
		o, _ := c.Origin("store.s3.bucket")
		return nil, stopf("store.s3.bucket is %q at %s, not %s; delete that key or join that bucket", set, tilde(o.String(), env.home), bucket)
	} else if bucket == "" {
		bucket = set
	}
	if p.region, err = resolveRegion(c, cfg, p.run, bucket); err != nil {
		return nil, err
	}
	if p.bucket = bucket; p.bucket == "" {
		account, ok := s3setup.ConfigAccount(cfg, p.run)
		if !ok {
			return nil, stopf("%s; or pass the bucket the first machine printed: `recall init --join s3://<bucket>`", accountFix(p.run, p.region))
		}
		p.bucket = store.NamespacedBucket(account, p.region)
	}
	return p, nil
}

// readStore reads, after the confirmation, which machines archive to the
// bucket a machine joins and which proposes.
func (p *s3Setup) readStore(ctx context.Context) error {
	say("Reading s3://%s with the profile %s: which machines archive there, and which proposes.\n", p.bucket, profileName(p.run))
	st, err := storeOpen(ctx, p.storeSettings())
	if store.CredsFailure(err) {
		return err
	}
	if err != nil {
		return fmt.Errorf("the bucket %s doesn't open with the profile %s: %s", p.bucket, profileName(p.run), sdkErr(err, p.home))
	}
	if err := store.CheckStoreCreds(ctx, st); err != nil {
		return err
	}
	hosts := map[string]bool{}
	for _, h := range p.harnesses {
		keys, err := st.List(ctx, h+"/")
		if err != nil {
			if store.IsNotFound(err) {
				return fmt.Errorf("no bucket %s answers with the profile %s; check the name the first machine printed", p.bucket, profileName(p.run))
			}
			return fmt.Errorf("the bucket %s didn't list with the profile %s: %s", p.bucket, profileName(p.run), sdkErr(err, p.home))
		}
		for _, k := range keys {
			if _, host, _, ok := archive.ParseKey(k); ok {
				hosts[host] = true
			}
		}
	}
	for h := range hosts {
		p.hosts = append(p.hosts, h)
	}
	sort.Strings(p.hosts)
	if p.claim, err = loop.ReadClaim(ctx, st); store.CredsFailure(err) {
		return err
	} else if err != nil {
		return fmt.Errorf("the bucket %s didn't read with the profile %s: %s", p.bucket, profileName(p.run), sdkErr(err, p.home))
	}
	p.claimed = true
	say("%s\n", foundStore(p.hosts, p.claim))
	return nil
}

// namespaceRegion is the region an account regional namespace name carries.
func namespaceRegion(bucket string) string {
	if !strings.HasSuffix(bucket, "-an") {
		return ""
	}
	parts := strings.Split(strings.TrimSuffix(bucket, "-an"), "-")
	for i, part := range parts {
		if len(part) == 12 && strings.Trim(part, "0123456789") == "" && i+1 < len(parts) {
			region := strings.Join(parts[i+1:], "-")
			if store.InNamespace(bucket, region) {
				return region
			}
		}
	}
	return ""
}

// foundStore says who uses a store a machine joins.
func foundStore(hosts []string, claim string) string {
	used := "Found a recall store"
	others := append([]string{}, hosts...)
	if claim != "" && !containsString(others, claim) {
		others = append(others, claim)
		sort.Strings(others)
	}
	if len(others) > 0 {
		used += " used by " + joinAnd(others)
	}
	switch {
	case claim == "" && len(others) == 0:
		return used + ", empty, with no machine writing proposals yet. This machine will archive and observe; `recall init --claim` makes it the proposing machine."
	case claim == "":
		return used + ", with no machine writing proposals yet. This machine will archive and observe; `recall init --claim` makes it the proposing machine."
	case len(others) == 1:
		return used + ", which writes proposals. This machine will archive and observe."
	}
	return used + "; " + claim + " writes proposals. This machine will archive and observe."
}

func joinAnd(xs []string) string {
	switch len(xs) {
	case 1:
		return xs[0]
	case 2:
		return xs[0] + " and " + xs[1]
	}
	return strings.Join(xs[:len(xs)-1], ", ") + ", and " + xs[len(xs)-1]
}

// storeSettings is the store the run profile reaches.
func (p *s3Setup) storeSettings() config.StoreSettings {
	return config.StoreSettings{Kind: "s3", S3: config.S3Settings{Profile: p.run, Region: p.region, Bucket: p.bucket, Endpoint: p.endpoint}}
}

// setUp runs after the confirmation: it reads the account if it must,
// creates the bucket with its policy unless one exists, checks the run
// profile writes, and reads the claim. It writes no config.
func (p *s3Setup) setUp(ctx context.Context, host string) error {
	// Retrieving each profile's credentials first keeps a failure from
	// reading as a refusal or a missing bucket.
	if p.bucket == "" {
		if err := p.resolveAccount(ctx); err != nil {
			return err
		}
	} else if p.admin != nil {
		if err := store.CheckCreds(ctx, p.cfg, p.setup); err != nil {
			return err
		}
	}
	if p.admin != nil {
		exists, err := p.admin.Exists(ctx)
		if err != nil {
			return err
		}
		if exists {
			p.existed = true
			doc, _ := json.MarshalIndent(s3setup.HTTPSOnlyPolicy(p.bucket, p.region), "", "  ")
			say("bucket: s3://%s exists, so init leaves its policy as it is; to deny requests not made over HTTPS, merge this into it:\n", p.bucket)
			fmt.Printf("%s\n", doc)
		} else {
			if err := p.admin.Create(ctx); err != nil {
				if errors.Is(err, s3setup.ErrNoPolicy) {
					p.created, p.noPolicy = true, true
				}
				return err
			}
			p.created = true
			say("bucket: created s3://%s in %s, with the HTTPS-only policy; `aws s3api delete-bucket --bucket %s --region %s` deletes it once it is empty\n", p.bucket, p.region, p.bucket, p.region)
		}
	}
	st, err := storeOpen(ctx, p.storeSettings())
	if store.CredsFailure(err) {
		return err
	}
	if err != nil {
		return fmt.Errorf("the bucket %s doesn't open with the profile %s: %s", p.bucket, profileName(p.run), sdkErr(err, p.home))
	}
	if err := store.CheckStoreCreds(ctx, st); err != nil {
		return err
	}
	if err := s3setup.WriteCheck(ctx, st, p.bucket, p.region, host); err != nil {
		return err
	}
	say("bucket: the run profile %s wrote and deleted %s\n", profileName(p.run), s3setup.WriteCheckKey(host))
	if p.claim, err = loop.ReadClaim(ctx, st); store.CredsFailure(err) {
		return err
	} else if err != nil {
		return fmt.Errorf("reading %s with the profile %s: %s", claimObjects, profileName(p.run), sdkErr(err, p.home))
	}
	p.claimed = true
	return nil
}

// initSetupFailed reports a step after the confirmation that failed: it
// writes no config and takes no claim, runs the backfill's observe and
// report on this machine, and proposes nothing.
func initSetupFailed(ctx context.Context, env *archiveEnv, after *config.Settings, ch initChoice, err error) int {
	p := ch.s3
	say("init: %s.\n", errText(err))
	switch {
	case p.noPolicy:
		doc, _ := json.Marshal(s3setup.HTTPSOnlyPolicy(p.bucket, p.region))
		say("The bucket s3://%s exists, and its HTTPS-only policy wasn't applied. Apply it with a profile that has s3:PutBucketPolicy:\n", p.bucket)
		fmt.Printf("  aws s3api put-bucket-policy --bucket %s --region %s --policy '%s'\n", p.bucket, p.region, doc)
	case p.created:
		say("The bucket s3://%s stays as init created it, with its HTTPS-only policy.\n", p.bucket)
	case p.existed:
		say("The bucket s3://%s stays as it was.\n", p.bucket)
	case p.admin != nil:
		fmt.Println("No bucket was created.")
	}
	say("No config was written and no claim was taken.\n")
	if ch.window != "" {
		say("\nThe backfill observes and reports on this machine only; it makes no further call to the bucket.\n")
		planned := *env
		planned.settings = after
		planned.offline = true
		if code := localRulesSync(ctx, &planned); code == 0 {
			initBackfill(ctx, &planned, ch.window, false)
		}
	}
	n, _ := store.Waiting(config.PendingDir(env.home), config.UploadedDir(env.home))
	if n > 0 {
		say("\nThis machine's %d %s wait in %s, and its rule ledger is %s; nothing reached the bucket.\n",
			n, plural(n, "observation", "observations"), tilde(config.PendingDir(env.home), env.home), tilde(config.LedgerPath(env.home), env.home))
	}
	switch {
	case store.CredsFailure(err):
		say("Once those credentials work, run `recall init` again.\n")
	case p.noPolicy:
		say("Then run `recall init` again to finish: it finds the bucket and only prints the HTTPS-only statement, and never puts a policy.\n")
	default:
		say("Once the profile has that grant, run `recall init` again.\n")
	}
	if n > 0 {
		say("The first `recall sync` after that uploads what waits here and proposes; init proposed nothing.\n")
	}
	return 1
}

// localRulesSync is learnRulesSync on this machine's ledger copy alone,
// for a store that can't be written yet.
func localRulesSync(ctx context.Context, env *archiveEnv) int {
	release, ok := state.Lock(loop.LockPath(env.home), loop.LockStale, env.clk.Now())
	if !ok {
		say("rules: %s\n", lockNote(env))
		return 0
	}
	defer release()
	path := config.LedgerPath(env.home)
	ledger, err := learn.LoadLedger(path)
	if err != nil {
		return fail(err)
	}
	repos, err := loop.Repos(ctx, env.loop())
	if err != nil {
		return fail(err)
	}
	if _, err := ledger.SyncTargets(loop.LedgerTargets(env.loop(), repos), env.clk.Now()); err != nil {
		return fail(err)
	}
	if err := ledger.Save(path); err != nil {
		return fail(err)
	}
	return 0
}

// lockNote says init skipped its rules sync for a held state lock.
func lockNote(env *archiveEnv) string {
	return "skipped; another recall run holds " + tilde(loop.LockPath(env.home), env.home) + "; `recall learn rules sync` puts the rules on the ledger once it finishes"
}

// s3Weekly is this machine's archives' compressed size a week, summed
// over the enabled agents; 0 when none reads.
func s3Weekly(env *archiveEnv) float64 {
	total := 0.0
	for _, h := range env.harnesses {
		if w, err := archive.EstimateWeekly(h, config.RetentionDays(h.Name(), env.home), env.clk.Now()); err == nil {
			total += w.Bytes
		}
	}
	return total
}

// s3LaterFiles names each config file loaded after init's drop-in that
// sets another profile, region, or bucket than init uses; seen before the
// summary, so it can say init takes no claim.
func s3LaterFiles(c *config.Config, p *s3Setup, home string) []string {
	var lines []string
	for _, k := range []struct{ key, want string }{
		{"store.s3.profile", p.run}, {"store.s3.region", p.region}, {"store.s3.bucket", p.name()},
	} {
		o, ok := c.Origin(k.key)
		got := configured(c, k.key)
		if !ok || got == k.want || filepath.Base(filepath.Dir(o.File)) != "config.d" || filepath.Base(o.File) <= config.SetFile {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s sets %s = %q, over the %q init uses, so this machine takes no claim and proposes nothing, and init writes no review or repo keys; fix that file, then run `recall init` again",
			tilde(o.String(), home), k.key, got, k.want))
	}
	return lines
}

// s3Overridden says when a config file loaded after init's drop-in names
// another profile, region, or bucket than the ones init checked, or "".
func s3Overridden(base string, got config.S3Settings, p *s3Setup, home string) string {
	c, err := config.Load(base)
	if err != nil {
		return ""
	}
	var lines []string
	for _, k := range []struct{ key, got, want string }{
		{"store.s3.profile", got.Profile, p.run},
		{"store.s3.region", got.Region, p.region},
		{"store.s3.bucket", got.Bucket, p.name()},
	} {
		if k.got == k.want {
			continue
		}
		where := "a config file"
		if o, ok := c.Origin(k.key); ok {
			where = tilde(o.String(), home)
		}
		lines = append(lines, fmt.Sprintf("  %s sets %s = %q, over the %q init used", where, k.key, k.got, k.want))
	}
	if len(lines) == 0 {
		return ""
	}
	return "warning: a config file loaded after " + config.SetFile + " overrides what init checked, so init takes no claim and proposes nothing:\n" +
		strings.Join(lines, "\n") + "\n  fix that file, then run `recall init` again"
}
