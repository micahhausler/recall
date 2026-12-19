package review

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A base's first segment is a remote only when the repo has one by that
// name: a local branch with a slash in its name is read as it is.
func TestRuleLandedLocalBaseWithSlash(t *testing.T) {
	ctx := context.Background()
	isolate(t)
	repo := Resolve(t.TempDir())
	run(t, repo, "init", "-q", "-b", "feature/rules")
	const rule = "Run the linter before every commit."
	if err := os.WriteFile(filepath.Join(repo, "CLAUDE.md"), []byte("# rules\n\n- one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "add", "-A")
	run(t, repo, "commit", "-q", "-m", "seed")
	if err := os.WriteFile(filepath.Join(repo, "CLAUDE.md"), []byte("# rules\n\n- one\n- "+rule+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "commit", "-q", "-a", "-m", "add: lint")
	p := Published{Repo: repo, Branch: "learn-x", Base: "feature/rules", Commit: run(t, repo, "rev-parse", "HEAD")}
	if v, _, err := (Branch{}).Verdict(ctx, p); v != Merged || err != nil {
		t.Errorf("verdict %s, %v; want merged", v, err)
	}
	if landed, ok := GitDirs(nil).RuleLanded(ctx, p, rule, MergeRange{}); !landed || !ok {
		t.Errorf("RuleLanded = %v, %v; want true, true", landed, ok)
	}
}

// A review's place is a pull request URL, and anything else gets no gh
// call.
func TestPRVerdictWantsAPullRequestURL(t *testing.T) {
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\necho ran > '"+gh+".ran'\necho '{\"state\":\"MERGED\"}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, where := range []string{"-x", " --repo=you/other", "12", "learn-x", "you/example#12", ""} {
		v, _, err := (&PR{GH: gh}).Verdict(context.Background(), Published{Where: where})
		if err == nil || !strings.Contains(err.Error(), "not a pull request URL") {
			t.Errorf("%q: verdict %q, %v; want an error saying it isn't a pull request URL", where, v, err)
		}
		if _, serr := os.Stat(gh + ".ran"); serr == nil {
			t.Fatalf("%q: gh ran for a place that isn't a pull request URL", where)
		}
	}
	if v, _, err := (&PR{GH: gh}).Verdict(context.Background(), Published{Where: "https://example.com/you/example/pull/12"}); v != Merged || err != nil {
		t.Errorf("a pull request URL: verdict %q, %v; want merged", v, err)
	}
}
