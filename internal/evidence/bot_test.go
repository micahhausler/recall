package evidence

import (
	"context"
	"strings"
	"testing"
	"time"
)

// GraphQL names an app by its slug, with no [bot] suffix, and says it is a
// Bot.
func TestBotCommentWithoutSuffix(t *testing.T) {
	resp := `{"data": {"viewer": {"login": "you"}, "repository": {"pullRequests": {"nodes": [
	{
		"number": 4, "title": "Fix", "author": {"login": "you"},
		"updatedAt": "2026-11-10T10:00:00Z",
		"commits": {"nodes": [{"commit": {"messageBody": "x\n\nCo-Authored-By: Claude <noreply@example.com>"}}]},
		"comments": {"nodes": [
			{"author": {"__typename": "Bot", "login": "claude"}, "body": "coverage went down", "createdAt": "2026-11-10T09:00:00Z"},
			{"author": {"__typename": "User", "login": "reviewer"}, "body": "use the injected clock", "createdAt": "2026-11-10T09:10:00Z"}
		]},
		"reviews": {"nodes": []},
		"reviewThreads": {"nodes": []},
		"head": {"nodes": []}
	}
]}}}}`
	var query string
	run := func(ctx context.Context, args ...string) ([]byte, error) {
		for _, a := range args {
			if q, ok := strings.CutPrefix(a, "query="); ok {
				query = q
			}
		}
		return []byte(resp), nil
	}
	g := &GitHub{Repos: []string{"github.com/you/example"}, run: run}
	items, err := g.Items(context.Background(), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(items) != 1 || items[0].Author != "reviewer" {
		t.Errorf("items = %+v, %v; want only the reviewer's comment", items, err)
	}
	if !strings.Contains(query, "__typename") {
		t.Error("the query doesn't ask what kind of account wrote a comment")
	}
}
