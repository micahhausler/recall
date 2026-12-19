package tokens

import (
	"maps"
	"slices"
	"testing"
)

func TestSet(t *testing.T) {
	for text, want := range map[string][]string{
		"Pushes, pushed, and PUSHING to the branch": {"branch", "push"},
		"The owner's zsh config":                    {"config", "owner", "s", "zsh"},
		"":                                          {},
	} {
		got := slices.Sorted(maps.Keys(Set(text)))
		if !slices.Equal(got, want) {
			t.Errorf("Set(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestStem(t *testing.T) {
	for w, want := range map[string]string{
		"push": "push", "pushing": "push", "pushed": "push", "boxes": "box",
		"rules": "rule", "rule": "rule", "is": "is", "sing": "sing", "note": "note", "not": "not",
		"running": "run", "added": "add", "agreed": "agre", "agree": "agre", "status": "status",
	} {
		if got := stem(w); got != want {
			t.Errorf("stem(%q) = %q, want %q", w, got, want)
		}
	}
}

// A word ending in e shares its stem with its inflections.
func TestStemSharesSilentE(t *testing.T) {
	for _, group := range [][]string{
		{"file", "files", "filed", "filing"},
		{"rebase", "rebased", "rebasing", "rebases"},
		{"make", "makes", "making"},
		{"use", "uses", "used", "using"},
		{"hook", "hooks", "hooked"},
	} {
		want := stem(group[0])
		for _, w := range group[1:] {
			if got := stem(w); got != want {
				t.Errorf("stem(%q) = %q, want %q like %q", w, got, want, group[0])
			}
		}
	}
}
