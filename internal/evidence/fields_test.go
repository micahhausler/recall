package evidence

import (
	"context"
	"strings"
	"testing"
	"time"
)

// gh api -F turns a value that reads as a number, true, false, or null into
// that JSON type, and the query's variables are strings.
func TestRepoNamedLikeANumber(t *testing.T) {
	var got []string
	run := func(ctx context.Context, args ...string) ([]byte, error) {
		got = args
		return []byte(`{"data": {"viewer": {"login": "you"}, "repository": {"pullRequests": {"nodes": []}}}}`), nil
	}
	g := &GitHub{Repos: []string{"github.com/1234/2048"}, run: run}
	if _, err := g.Items(context.Background(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	for i, a := range got {
		if a == "owner=1234" || a == "name=2048" {
			if got[i-1] != "-f" {
				t.Errorf("gh api gets %s %s: -F sends %s as a number, and the query declares a String", got[i-1], a, strings.SplitN(a, "=", 2)[1])
			}
		}
	}
}
