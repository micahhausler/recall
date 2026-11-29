package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/prompt"
)

// The default path's caps: a new question there needs someone to decide
// it's worth it. The follow-up to "See results now?" and the closing
// confirmation don't count toward maxDefaultQuestions.
const (
	maxDefaultQuestions = 5
	maxDefaultTyped     = 0
)

// On a fresh machine whose sessions ran in repos, so every default
// question shows, Enter through init stays within the caps.
func TestInitDefaultPathQuestionCap(t *testing.T) {
	h := newInitHome(t, nil)
	dir := filepath.Join(h.home, "src", "alpha")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q")
	writeInitSession(t, h.home, "alpha0", "run go vet before you say it's done", dir, 24*time.Hour)
	var questions, typed, rest []string
	initAsked = func(k prompt.Kind, q string) {
		switch {
		case k == prompt.Text:
			typed = append(typed, q)
		case q == proposeNowQuestion || q == initConfirmQuestion:
			rest = append(rest, q)
			return
		}
		questions = append(questions, q)
	}
	t.Cleanup(func() { initAsked = nil })
	h.runInit(t, strings.Repeat(enter, 12))
	if len(questions) > maxDefaultQuestions {
		t.Errorf("init asked %d questions on the default path, cap %d: %q", len(questions), maxDefaultQuestions, questions)
	}
	if len(typed) > maxDefaultTyped {
		t.Errorf("init asked %d typed questions on the default path, cap %d: %q", len(typed), maxDefaultTyped, typed)
	}
	if want := []string{proposeNowQuestion, initConfirmQuestion}; strings.Join(rest, "|") != strings.Join(want, "|") {
		t.Errorf("follow-up and confirmation = %q, want %q", rest, want)
	}
	if len(questions) != maxDefaultQuestions || !strings.Contains(strings.Join(questions, "|"), "Which of these repos") {
		t.Errorf("questions = %q, want all %d default questions, the repos one among them", questions, maxDefaultQuestions)
	}
}
