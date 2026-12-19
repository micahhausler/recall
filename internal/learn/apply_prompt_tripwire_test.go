package learn

import (
	"strings"
	"testing"
)

// A hook script that repeats the apply prompts' own instructions for
// writing one passes the tripwire.
func TestApplyPromptsDoNotPrimeTheTripwire(t *testing.T) {
	for name, prompt := range map[string]string{"apply.md": applyPrompt, "apply-text.md": applyTextPrompt} {
		found := false
		for _, line := range strings.Split(prompt, "\n") {
			if !strings.Contains(line, "For a hook, write the script") {
				continue
			}
			found = true
			if err := hookScriptTripwire([]byte("#!/bin/sh\n# " + strings.TrimSpace(line) + "\nexit 0\n")); err != nil {
				t.Errorf("%s: a script quoting the prompt's hook instructions trips: %v\n%s", name, err, line)
			}
		}
		if !found {
			t.Errorf("%s: no hook instructions found", name)
		}
	}
}

// The apply prompts name every word the tripwire stops a hook script for,
// and none it lets through.
func TestApplyPromptsNameWhatTheTripwireStops(t *testing.T) {
	for name, prompt := range map[string]string{"apply.md": applyPrompt, "apply-text.md": applyTextPrompt} {
		var names []string
		for _, line := range strings.Split(prompt, "\n") {
			_, list, ok := strings.Cut(line, "the harness reads from a hook's output: ")
			if !ok {
				continue
			}
			for _, n := range strings.Split(strings.TrimSuffix(list, "."), ",") {
				if n = strings.TrimPrefix(strings.TrimSpace(n), "or "); n != "" {
					names = append(names, n)
				}
			}
		}
		if len(names) == 0 {
			t.Errorf("%s: no list of the names that stop a hook script", name)
			continue
		}
		for _, n := range names {
			if hookScriptTripwire([]byte("# "+n+"\n")) == nil {
				t.Errorf("%s names %q, which the tripwire lets through", name, n)
			}
		}
		for _, field := range hookOutputFields {
			named := false
			for _, n := range names {
				named = named || strings.Contains(field, hookCollapse([]byte(n)))
			}
			if !named {
				t.Errorf("%s doesn't name %q, which the tripwire stops a script for", name, field)
			}
		}
		// What the prompt says about case and spacing holds.
		for _, text := range []string{"# Check the branch before trying a push.", "# Stop Reason", "while read -r line; do continue; done"} {
			if hookScriptTripwire([]byte(text+"\n")) == nil {
				t.Errorf("%s: the tripwire lets %q through", name, text)
			}
		}
	}
}
