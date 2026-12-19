package evidence

import (
	"context"
	"testing"
	"time"

	"github.com/micahhausler/recall/internal/credential"
)

const ownerResp = `{"data": {"viewer": {"login": "recall-you"}, "repository": {"pullRequests": {"nodes": [
	{
		"number": 4, "title": "Fix", "author": {"login": "recall-you"},
		"updatedAt": "2026-11-10T10:00:00Z",
		"commits": {"nodes": [{"commit": {"messageBody": "x\n\nCo-Authored-By: Claude <noreply@example.com>"}}]},
		"comments": {"nodes": [
			{"author": {"login": "You"}, "body": "use the injected clock here", "createdAt": "2026-11-10T09:00:00Z"}
		]},
		"reviews": {"nodes": []},
		"reviewThreads": {"nodes": []},
		"head": {"nodes": []}
	}
]}}}}`

// A login is one account however its letters are cased: the forge shows
// You, and the credential command's author typed you.
func TestOwnerLoginIgnoresCase(t *testing.T) {
	run := func(ctx context.Context, args ...string) ([]byte, error) { return []byte(ownerResp), nil }
	g := &GitHub{Repos: []string{"github.com/you/example"}, run: run,
		Credentials: &credential.Fake{Credential: credential.Credential{Token: "ghs_faketoken", Owner: "you"}}}
	items, err := g.Items(context.Background(), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, %v", items, err)
	}
	if !items[0].Owner {
		t.Errorf("a comment by %q isn't the owner's, and the credentials name %q as the owner", items[0].Author, "you")
	}
}
