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
		"rules": "rul", "goes": "goes", "is": "is", "sing": "sing",
	} {
		if got := stem(w); got != want {
			t.Errorf("stem(%q) = %q, want %q", w, got, want)
		}
	}
}
