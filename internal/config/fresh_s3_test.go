package config

import (
	"strings"
	"testing"
)

// The S3 answers plan the kind, run profile, region, and full bucket name,
// and keep a bucket name a file already sets.
func TestFreshS3(t *testing.T) {
	a := Answers{Store: "s3", S3: &S3Answer{Profile: "recall-run", Region: "us-west-2", Bucket: "chat-archive-123456789012-us-west-2-an"}}
	plan, _ := Fresh(loadText(t, ""), a, "")
	var got []string
	for _, kv := range plan {
		got = append(got, kv.Key+"="+kv.Value)
	}
	want := `store.kind="s3" store.s3.profile="recall-run" store.s3.region="us-west-2" store.s3.bucket="chat-archive-123456789012-us-west-2-an"`
	if strings.Join(got, " ") != want {
		t.Errorf("plan = %s", strings.Join(got, " "))
	}
	// A value set before init yields to the one init set up with.
	plan, _ = Fresh(loadText(t, "[store.s3]\nregion = \"us-east-2\"\nprofile = \"old\"\n"), a, "")
	got = nil
	for _, kv := range plan {
		got = append(got, kv.Key+"="+kv.Value)
	}
	if s := strings.Join(got, " "); !strings.Contains(s, `store.s3.profile="recall-run"`) || !strings.Contains(s, `store.s3.region="us-west-2"`) {
		t.Errorf("plan = %s", s)
	}
	// The default credential chain clears a profile set before.
	a.S3.Profile = ""
	plan, _ = Fresh(loadText(t, "[store.s3]\nprofile = \"old\"\n"), a, "")
	found := false
	for _, kv := range plan {
		found = found || (kv.Key == "store.s3.profile" && kv.Value == `""`)
	}
	if !found {
		t.Errorf("plan keeps the old profile: %v", plan)
	}
}
