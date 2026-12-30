package learn

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/micahhausler/recall/internal/review"
)

// testHome is resolved, as real paths are: /home is a symlink on macOS.
var testHome = review.Resolve("/home/you")

// TestMain keeps git from finding a repository at or above the temp dir.
func TestMain(m *testing.M) {
	if os.Getenv("GIT_CEILING_DIRECTORIES") == "" {
		root := os.Getenv("GOTMPDIR") // where t.TempDir goes
		if root == "" {
			root = os.TempDir()
		}
		if abs, err := filepath.Abs(root); err == nil {
			os.Setenv("GIT_CEILING_DIRECTORIES", abs)
		}
	}
	os.Exit(m.Run())
}
