package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/store"
)

// stsDenied and imdsMissing are credential failures that aren't a
// credential_process's: an AssumeRole 403 and an instance with no role.
var (
	stsDenied   = errors.New("operation error STS: AssumeRole, https response error StatusCode: 403, RequestID: x, api error AccessDenied: User: arn:aws:iam::123456789012:user/you is not authorized to perform: sts:AssumeRole")
	imdsMissing = errors.New("failed to refresh cached credentials, no EC2 IMDS role found, operation error ec2imds: GetMetadata, http response error StatusCode: 404, request to EC2 IMDS failed")
)

func noRefusal(t *testing.T, where, out string) {
	t.Helper()
	for _, not := range []string{"refused", "Once the profile has that grant", "needs s3:"} {
		if strings.Contains(out, not) {
			t.Errorf("%s: output has %q:\n%s", where, not, out)
		}
	}
}

// A setup profile whose credentials fail stops before any bucket call,
// as a credentials failure, never a refusal or a missing bucket.
func TestInitSetupProfileCredsFail(t *testing.T) {
	for name, cause := range map[string]error{"sts": stsDenied, "imds": imdsMissing} {
		h := newS3Init(t, nil)
		h.credErr = cause
		code, out, errText := h.runInitCode(t, true, s3FirstKeys)
		all := out + errText
		if code != 1 || !strings.Contains(all, store.CredsFailed("recall-setup")) {
			t.Errorf("%s: exit %d:\n%s", name, code, all)
		}
		noRefusal(t, name, all)
		if n := len(h.calls("HeadBucket", "CreateBucket", "PutBucketPolicy", "Put ")); n != 0 {
			t.Errorf("%s: calls after a credentials failure: %v", name, h.log)
		}
	}
}

// A run profile whose credentials fail stops before the write check.
func TestInitRunProfileCredsFail(t *testing.T) {
	h := newS3Init(t, nil)
	h.runCreds = stsDenied
	code, out, errText := h.runInitCode(t, true, s3FirstKeys)
	all := out + errText
	if code != 1 || !strings.Contains(all, store.CredsFailed("recall-run")) {
		t.Errorf("exit %d:\n%s", code, all)
	}
	noRefusal(t, "run", all)
	if n := len(h.calls("Put ", "Get ", "PutIfAbsent ")); n != 0 {
		t.Errorf("store calls after a credentials failure: %v", h.log)
	}
}

// Joining with a run profile whose credentials fail reads nothing.
func TestInitJoinCredsFail(t *testing.T) {
	h := newS3Init(t, vetSessions)
	h.joinStore(t)
	h.runCreds = imdsMissing
	code, out, errText := h.runInitCode(t, true, "3"+enter+enter+"5"+enter+enter, "--join", "s3://"+testBucket)
	all := out + errText
	if code == 0 || !strings.Contains(all, store.CredsFailed("recall-run")) {
		t.Errorf("exit %d:\n%s", code, all)
	}
	noRefusal(t, "join", all)
	if n := len(h.calls("List ", "Get ")); n != 0 {
		t.Errorf("store calls after a credentials failure: %v", h.log)
	}
}

// Doctor's write check on failing credentials says to fix them.
func TestDoctorWriteCheckCredsFail(t *testing.T) {
	f := newDoctorFixture(t, doctorS3TOML+"profile = \"recall-run\"\n")
	var log []string
	f.deps.openStore = func(context.Context, *archiveEnv) (store.Store, error) {
		return recordingStore{Mem: store.NewMem(), log: &log, creds: store.CredsError("recall-run", stsDenied)}, nil
	}
	_, out := f.run(t, doctorOpts{yes: true})
	if !strings.Contains(out, "- bucket write: "+store.CredsFailed("recall-run")) || !strings.Contains(out, "fix: fix the run profile's credentials") {
		t.Errorf("output:\n%s", out)
	}
	noRefusal(t, "doctor", out)
	for _, l := range log {
		if strings.Contains(l, "write-check") {
			t.Errorf("wrote after a credentials failure: %v", log)
		}
	}
}

// One profile for both run and setup that fails stops before any bucket
// call, naming that profile.
func TestInitSameProfileCredsFail(t *testing.T) {
	h := newS3Init(t, nil)
	h.credErr = stsDenied
	h.runCreds = stsDenied
	code, out, errText := h.runInitCode(t, true, "2"+enter+"3"+enter+"3"+enter+enter+enter+enter+enter+enter)
	all := out + errText
	if code != 1 || !strings.Contains(all, store.CredsFailed("recall-run")) || strings.Contains(all, store.CredsFailed("recall-setup")) {
		t.Errorf("exit %d:\n%s", code, all)
	}
	noRefusal(t, "same profile", all)
	if n := len(h.calls("HeadBucket", "CreateBucket", "PutBucketPolicy", "Put ", "Get ")); n != 0 {
		t.Errorf("calls after a credentials failure: %v", h.log)
	}
}
