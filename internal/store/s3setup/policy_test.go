package s3setup

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/micahhausler/aws-iam-policy/policy"
)

var updatePolicies = flag.Bool("update", false, "rewrite docs/policies from the policy builders")

// policyFiles is every policy docs/policies holds, built with the
// placeholders docs/store.md shows.
func policyFiles() map[string]policy.Policy {
	return map[string]policy.Policy{
		"setup.json":      SetupPolicy(bkt, "us-west-2"),
		"run.json":        RunPolicy(bkt, "us-west-2", []string{"claude", "codex", "kiro"}),
		"https-only.json": HTTPSOnlyPolicy(bkt, "us-west-2"),
	}
}

// Each checked-in policy equals its builder's, as a policy value.
func TestPolicyFiles(t *testing.T) {
	for name, built := range policyFiles() {
		path := filepath.Join("..", "..", "..", "docs", "policies", name)
		if *updatePolicies {
			data, err := json.MarshalIndent(built, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got policy.Policy
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if !built.Equal(&got) {
			t.Errorf("docs/policies/%s differs from its builder; regenerate it with `go generate ./hack/gendocs`", name)
		}
	}
}
