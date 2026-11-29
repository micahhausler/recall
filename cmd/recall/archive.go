package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/archive"
	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/credential"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/harness/adapters"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/model/runners"
	"github.com/micahhausler/recall/internal/store"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const archiveUsage = `Usage:
  recall archive-chats run [--lookback N] [--dry-run [--offline]]  upload missing weeks
  recall archive-chats build WEEK OUT    write one week's tarball locally (WEEK like 2026-W45)

` + "`recall archive-chats run` and `build` are the old names for `recall archive`\n" +
	"and `recall archive build`. `recall init` sets up the bucket, `recall status`\n" +
	"shows the store, and `recall config doctor` checks it.\n"

// movedVerbs are the archive-chats verbs that left, and what replaced each.
var movedVerbs = map[string]string{
	"setup":    "recall init sets the bucket up: answer \"yes, and other machines will join\"; docs/store.md has the policies",
	"policy":   "docs/store.md has both IAM policies; recall init prints them before its summary whenever it sets up or joins an s3 store",
	"estimate": "recall init shows the cost on its summary screen",
	"check":    "recall config doctor checks the run profile's credentials can write to the bucket, and recall status shows the store's settings",
	"info":     "recall status shows the store's settings and this machine's uploads",
}

type archiveEnv struct {
	home      string
	settings  *config.Settings
	harnesses []harness.Harness
	clk       clock.Clock
	// runner and editor, when set, stand in for the harness CLI the learn
	// steps call through; tests inject fakes here.
	runner model.Runner
	editor model.Editor
	// creds is the credential source, once credentials opened it; tests
	// set it to stand in for the command.
	creds credential.Source
	// offline: the store answers every call with errOffline, so nothing
	// leaves this machine; init's backfill after a refused setup step.
	offline bool
	// noOwnerEvidence turns the owner-evidence check off; tests only.
	noOwnerEvidence bool
}

// newRunner is the model runner the map and reduce steps call through,
// listed under the learn.runner name.
func (e *archiveEnv) newRunner() (model.Runner, error) {
	if e.runner != nil {
		return e.runner, nil
	}
	return runners.Open(e.settings.Learn.Runner)
}

// newEditor is the editor the apply step calls through. A runner whose
// harness can't confine edits to the apply worktrees has none
// (model.ErrNoEditor), and apply runs it in text mode instead.
func (e *archiveEnv) newEditor() (model.Editor, error) {
	if e.editor != nil {
		return e.editor, nil
	}
	return runners.OpenEditor(e.settings.Learn.Runner)
}

func loadArchiveEnv() (*archiveEnv, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	c, err := loadConfig(config.DefaultBase(home))
	if err != nil {
		return nil, err
	}
	hostname, _ := os.Hostname()
	settings, err := c.Settings(home, shortHost(hostname))
	if err != nil {
		return nil, err
	}
	hs, err := adapters.Enabled(settings)
	if err != nil {
		return nil, err
	}
	return &archiveEnv{home: home, settings: settings, harnesses: hs, clk: clock.Real{}}, nil
}

// buildOptions are how this config builds a week's tarball.
func (e *archiveEnv) buildOptions() archive.Options {
	return archive.Options{Redact: e.settings.Archive.Redact}
}

func (e *archiveEnv) harnessNames() []string {
	names := make([]string, 0, len(e.harnesses))
	for _, h := range e.harnesses {
		names = append(names, h.Name())
	}
	return names
}

const archiveCmdUsage = `Usage:
  recall archive [--lookback N] [--dry-run [--offline]]
        upload each finished week missing from the store; the same step as
        recall archive-chats run
  recall archive build WEEK OUT
        write one week's tarball locally (WEEK like 2026-W45)
`

// archiveOpts are the archive verbs' flags.
type archiveOpts struct {
	lookback int
	dryRun   bool
	offline  bool
}

// archiveFlags registers on fs the flags the named archive verbs use.
func archiveFlags(fs *pflag.FlagSet, verbs ...string) *archiveOpts {
	o := &archiveOpts{}
	uses := func(want string) bool {
		for _, v := range verbs {
			if v == want {
				return true
			}
		}
		return false
	}
	if uses("run") {
		fs.IntVar(&o.lookback, "lookback", 0, fmt.Sprintf("complete weeks to check (default %d)", archive.DefaultLookback))
		fs.BoolVar(&o.offline, "offline", false, "with --dry-run: no store calls")
	}
	if uses("run") {
		fs.BoolVar(&o.dryRun, "dry-run", false, "build tarballs and report, upload nothing")
	}
	return o
}

func newArchiveChatsCmd() *cobra.Command {
	var o *archiveOpts
	c := &cobra.Command{
		Use:  "archive-chats",
		Long: archiveUsage,
		Args: cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usageError{c, ""}
			}
			return startArchive(c, "run", *o, args)
		},
	}
	o = archiveFlags(c.PersistentFlags(), "run", "build")
	for _, verb := range []string{"run", "build"} {
		c.AddCommand(&cobra.Command{
			Use:  verb,
			Args: cobra.ArbitraryArgs,
			RunE: func(c *cobra.Command, args []string) error { return startArchive(c, c.Name(), *o, args) },
		})
	}
	for _, verb := range slices.Sorted(maps.Keys(movedVerbs)) {
		c.AddCommand(&cobra.Command{
			Use:                verb,
			DisableFlagParsing: true,
			Args:               cobra.ArbitraryArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				fmt.Fprintf(os.Stderr, "recall: archive-chats %s was removed; %s\n", c.Name(), movedVerbs[c.Name()])
				return exitCode(2)
			},
		})
	}
	return c
}

// newArchiveCmd is recall archive: the upload, or build with a word.
func newArchiveCmd() *cobra.Command {
	var o *archiveOpts
	c := &cobra.Command{
		Use:  "archive",
		Long: archiveCmdUsage,
		Args: noArgs,
		RunE: func(c *cobra.Command, args []string) error { return startArchive(c, "run", *o, args) },
	}
	o = archiveFlags(c.Flags(), "run")
	c.AddCommand(&cobra.Command{
		Use:  "build WEEK OUT",
		Args: exactly(2),
		RunE: func(c *cobra.Command, args []string) error { return startArchive(c, "build", archiveOpts{}, args) },
	})
	return c
}

// startArchive rejects a --lookback below 1, then runs one archive verb;
// unset, the run checks DefaultLookback.
func startArchive(c *cobra.Command, verb string, o archiveOpts, args []string) error {
	if c.Flags().Changed("lookback") && o.lookback < 1 {
		fmt.Fprintln(os.Stderr, "recall: --lookback must be at least 1")
		return exitCode(2)
	}
	return exit(archiveExec(verb, o, args))
}

// archiveExec runs one archive verb; tests swap it to see what a spelling
// reaches.
var archiveExec = execArchive

func execArchive(cmd string, o archiveOpts, args []string) int {
	if o.offline && !o.dryRun {
		fmt.Fprintln(os.Stderr, "recall: --offline needs --dry-run")
		return 2
	}

	env, err := loadArchiveEnv()
	if err != nil {
		return fail(err)
	}
	ctx := context.Background()
	switch cmd {
	case "run":
		return archiveRun(ctx, env, o.lookback, o.dryRun, o.offline)
	case "build":
		return archiveBuild(env, args)
	default:
		fmt.Fprint(os.Stderr, archiveUsage)
		return 2
	}
}

// errOffline is every answer offlineStore gives.
var errOffline = errors.New("init isn't calling the bucket")

// offlineStore stands in for a store this run doesn't reach.
type offlineStore struct{}

func (offlineStore) PutIfAbsent(context.Context, string, io.Reader) error { return errOffline }
func (offlineStore) Put(context.Context, string, io.Reader) error         { return errOffline }
func (offlineStore) Get(context.Context, string) (io.ReadCloser, error)   { return nil, errOffline }
func (offlineStore) List(context.Context, string) ([]string, error)       { return nil, errOffline }
func (offlineStore) Head(context.Context, string) (store.Info, error) {
	return store.Info{}, errOffline
}
func (offlineStore) Delete(context.Context, string) error { return errOffline }

// storeOpen opens a store from its settings; tests swap it to fake s3.
var storeOpen = store.Open

// openStore opens the configured store and a dest renderer for messages.
func openStore(ctx context.Context, env *archiveEnv) (store.Store, func(string) string, error) {
	if env.offline {
		return offlineStore{}, func(key string) string { return key }, nil
	}
	st, err := storeOpen(ctx, env.settings.Store)
	if err != nil {
		return nil, nil, err
	}
	dest := func(key string) string { return filepath.Join(env.settings.Store.Path, key) }
	if s3st, ok := st.(*store.S3Store); ok {
		dest = func(key string) string { return "s3://" + s3st.Bucket() + "/" + key }
	}
	return st, dest, nil
}

// openObserveStore opens the store observe and report read through: on any
// kind but fs, analysis/ keys land in config.PendingDir first and pending
// is set.
func openObserveStore(ctx context.Context, env *archiveEnv) (st store.Store, pending *store.Pending, err error) {
	st, _, err = openStore(ctx, env)
	if err != nil || env.settings.Store.Kind == "fs" {
		return st, nil, err
	}
	pending, err = store.NewPending(config.PendingDir(env.home), config.UploadedDir(env.home), st)
	if err != nil {
		return nil, nil, err
	}
	return pending, pending, nil
}

// warnRemote says when the store didn't answer and only this machine's
// copy was read.
func warnRemote(pending *store.Pending) {
	if pending == nil {
		return
	}
	if err := pending.RemoteErr(); err != nil {
		fmt.Fprintf(os.Stderr, "recall: warning: the store didn't answer (%s); read and wrote only this machine's copy\n", scrubOut(err.Error()))
	}
}

// waitingGate stops a propose while this machine has observations the
// store lacks.
func waitingGate(env *archiveEnv) error {
	if env.settings.Store.Kind == "fs" {
		return nil
	}
	n, err := store.Waiting(config.PendingDir(env.home), config.UploadedDir(env.home))
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%d objects wait; run `recall sync`", n)
	}
	return nil
}

func archiveRun(ctx context.Context, env *archiveEnv, lookback int, dryRun, offline bool) int {
	if lookback == 0 {
		lookback = archive.DefaultLookback
	}
	r := newArchiveRunner(env)
	if !offline {
		st, dest, err := openStore(ctx, env)
		if err != nil {
			return fail(err)
		}
		r.Store, r.Dest = st, dest
	} else {
		r.Store = store.NewMem()
	}
	failed, err := r.Run(ctx, lookback, dryRun, offline)
	if err != nil {
		return fail(err)
	}
	if failed > 0 {
		return 1
	}
	return 0
}

// newArchiveRunner is the archive step for this config, with no store yet.
func newArchiveRunner(env *archiveEnv) *archive.Runner {
	return &archive.Runner{
		Harnesses: env.harnesses,
		Host:      env.settings.Host,
		Clock:     env.clk,
		Loc:       time.Local,
		Out:       os.Stdout,
		Err:       os.Stderr,
		Dest:      func(key string) string { return "s3://<bucket>/" + key },
		Build:     env.buildOptions(),
	}
}

func archiveBuild(env *archiveEnv, args []string) int {
	if len(args) != 2 {
		fmt.Fprint(os.Stderr, archiveUsage)
		return 2
	}
	w, err := archive.ParseWeek(args[0])
	if err != nil {
		return fail(err)
	}
	// The name says what the file is: a tar.zst that zstd and tar read.
	// Client-side encryption was removed, so an OUT asking for it is an
	// error, never a plaintext file with a misleading name.
	if strings.HasSuffix(args[1], ".age") {
		return fail(fmt.Errorf("%s asks for client-side encryption, a feature recall removed; write a plain .tar.zst and encrypt it yourself if you need to", args[1]))
	}
	opts := env.buildOptions()
	start, end := w.Bounds(time.Local)
	total := 0
	for _, h := range env.harnesses {
		files, err := h.WeekFiles(start, end)
		if err != nil {
			return fail(err)
		}
		if len(files) == 0 {
			continue
		}
		out := args[1]
		if len(env.harnesses) > 1 {
			out = h.Name() + "-" + out
		}
		built, size, err := archive.BuildFile(filepath.Dir(h.SourceDir()), files, out, opts)
		if err != nil {
			return fail(err)
		}
		note := ""
		if opts.Redact {
			note = fmt.Sprintf("; redacted %d secret-shaped token(s)", built.Redactions)
		}
		fmt.Printf("%s: %d files, %d bytes%s\n", out, len(built.Files), size, note)
		total += len(built.Files)
	}
	if total == 0 {
		fmt.Fprintf(os.Stderr, "recall: %s: no changed files\n", w)
		return 1
	}
	return 0
}
