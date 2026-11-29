package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/micahhausler/recall/internal/config"
)

// Kinds lists the registered backends, and Open's error names them.
func TestKinds(t *testing.T) {
	kinds := Kinds()
	if !slices.Contains(kinds, "fs") || !slices.Contains(kinds, "s3") || !slices.IsSorted(kinds) {
		t.Errorf("Kinds = %v", kinds)
	}
	_, err := Open(context.Background(), config.StoreSettings{Kind: "nope"})
	if err == nil || !strings.HasSuffix(err.Error(), "have "+strings.Join(kinds, ", ")) {
		t.Errorf("Open(nope) = %v", err)
	}
}
