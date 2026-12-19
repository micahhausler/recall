package recur

import (
	"testing"

	"github.com/micahhausler/recall/internal/config"
)

// A job runs whatever another job's schedule says.
func TestRunSetupIgnoresOtherJobs(t *testing.T) {
	s := &config.Settings{Recur: config.RecurSettings{Env: []string{"PATH=/a"}, Jobs: map[string]config.Job{
		"a":   {Name: "a", Schedule: "0 12 * * 1", Command: "x"},
		"bad": {Name: "bad", Schedule: "0 25 * * *", Command: "x"},
	}}}
	if _, err := LoadSetup(s, "/x/recall", "", "/home/you"); err == nil {
		t.Error("LoadSetup took hour 25")
	}
	set, err := RunSetup(s, "/x/recall", "", "/home/you")
	if err != nil || set.Env["PATH"] != "/a" {
		t.Errorf("RunSetup = %+v, %v; want recur.env and no error", set, err)
	}
	s.Recur.Env = []string{"nope"}
	if _, err := RunSetup(s, "/x/recall", "", "/home/you"); err == nil {
		t.Error("RunSetup took a recur.env entry with no =")
	}
}

func TestRunRefusesBadName(t *testing.T) {
	s := testSetup(t.TempDir())
	j := map[string]config.Job{"../x": {Name: "../x", Command: "true"}}
	if rc, err := s.Run("../x", j, nil); err == nil || rc != 2 {
		t.Errorf("Run = %d, %v; want a bad job name refused", rc, err)
	}
}
