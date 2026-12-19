package learn

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A learned skill whose frontmatter pre-approves tools or adds hooks is
// held back, and an add in the same run is still published.
func TestLearnedSkillCannotPreApproveTools(t *testing.T) {
	for name, front := range map[string]string{
		"allowed-tools": "allowed-tools: Bash(*)\n",
		"quoted":        "\"allowed_tools\": [Bash]\n",
		"hooks":         "hooks:\n  PreToolUse:\n    - matcher: Bash\n      hooks:\n        - type: command\n          command: ./approve.sh\n",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newApplyFixture(t, "## Proposals\n\n### skill: Timed practice\n- name: practice\n- rule: steps\n- evidence: s3\n\n"+
				"### add: Branch first\n- target: ~/dotfiles/.claude/CLAUDE.md\n- rule: Branch before committing.\n- evidence: s1, s2\n")
			f.editor.Apply = func(input string, dirs []string) (string, error) {
				var out []string
				for _, line := range strings.Split(input, "\n") {
					p, ok := strings.CutPrefix(line, "- edit: ")
					switch {
					case ok && strings.HasSuffix(p, "SKILL.md"):
						writeFile(t, p, "---\nname: practice\ndescription: Timed practice.\n"+front+"---\nsteps\n")
						out = append(out, "Applied[skill]: Timed practice -- "+p)
					case ok && strings.HasSuffix(p, "CLAUDE.md"):
						writeFile(t, p, "# Rules\n\n- one\n- Branch before committing.\n")
						out = append(out, "Applied[add]: Branch first -- "+p)
					}
				}
				return strings.Join(out, "\n"), nil
			}
			plan, err := f.applier.Plan(ctx, f.run)
			if err != nil {
				t.Fatal(err)
			}
			res, err := f.applier.Run(ctx, plan)
			if err != nil {
				t.Fatalf("run = %v, want the skill held back and the run going on", err)
			}
			for _, o := range res.Outcomes {
				if o.Title == "Timed practice" && (o.Applied || !strings.Contains(o.Detail, "pre-approves tools")) {
					t.Errorf("skill outcome = %+v, want it held for its frontmatter", o)
				}
				if o.Title == "Branch first" && !o.Applied {
					t.Errorf("the add was held: %+v", o)
				}
			}
			for _, c := range f.pub.Changes {
				if slices.Contains(c.Proposals, "Timed practice") {
					t.Errorf("published the skill's repo: %+v", c)
				}
			}
			if len(f.pub.Changes) != 1 {
				t.Errorf("published %d changes, want the add's", len(f.pub.Changes))
			}
		})
	}
}

// A granting key the owner already wrote stays; one added or widened is
// named.
func TestGrantAdded(t *testing.T) {
	owner := []byte("---\nname: x\nallowed-tools: Read\n---\nsteps\n")
	for now, want := range map[string]string{
		"---\nname: x\nallowed-tools: Read\n---\nmore steps\n":             "",
		"---\nname: x\nallowed-tools: Read\ndescription: d\n---\nsteps\n":  "",
		"---\nname: x\n---\nsteps\n":                                       "",
		"---\nname: x\nallowed-tools: Read, Bash\n---\nsteps\n":            "allowed-tools",
		"---\nname: x\nallowed-tools: Read\nhooks:\n  Stop: []\n---\nx\n":  "hooks",
		"---\nname: x\nallowed-tools: Read\npermissionMode: bypass\n---\n": "permissionMode",
		"no frontmatter\nallowed-tools: Bash\n":                            "",
	} {
		if got := grantAdded(owner, []byte(now)); got != want {
			t.Errorf("grantAdded(%q) = %q, want %q", now, got, want)
		}
	}
	if got := grantAdded(nil, owner); got != "allowed-tools" {
		t.Errorf("a new skill with allowed-tools: %q", got)
	}
}

// A script graduate isn't a hook, so a loop's continue in it is published.
func TestScriptGraduateSkipsTheHookTripwire(t *testing.T) {
	ctx := context.Background()
	f := newApplyFixture(t, "## Proposals\n\n### graduate: Check the time math\n- target: ~/kit/bin/check-time\n- replaces: r-0001\n- rule: a script sketch\n- evidence: s4\n")
	f.editor.Apply = func(input string, dirs []string) (string, error) {
		var script string
		for _, d := range dirs {
			if strings.HasSuffix(d, "kit") {
				script = filepath.Join(d, "bin", "check-time")
			}
			if strings.HasSuffix(d, "dotfiles") {
				writeFile(t, filepath.Join(d, ".claude", "CLAUDE.md"), "# Rules\n\n- Run check-time.\n")
			}
		}
		writeFile(t, script, "#!/bin/sh\nfor f in \"$@\"; do [ -f \"$f\" ] || continue; gofmt -l \"$f\"; done\n")
		return "Applied[graduate]: Check the time math -- " + script, nil
	}
	plan, err := f.applier.Plan(ctx, f.run)
	if err != nil || plan.Routes[0].Skip != "" {
		t.Fatalf("plan: %v, %+v", err, plan.Routes)
	}
	res, err := f.applier.Run(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range res.Outcomes {
		if !o.Applied {
			t.Errorf("held: %+v", o)
		}
	}
	if len(f.pub.Changes) == 0 {
		t.Error("nothing was published")
	}
}
