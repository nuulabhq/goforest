package forest_test

import (
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
)

func TestDiskHealthCheck(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{"", ".", dir} {
		check := forest.DiskHealthCheck("", path, 0)
		if err := check.Check(t.Context()); err != nil {
			t.Errorf("check %q: %v", path, err)
		}
	}
	check := forest.DiskHealthCheck("storage", dir, math.MaxUint64)
	if err := check.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "below minimum") {
		t.Errorf("expected insufficient disk space, got %v", err)
	}
	missing := filepath.Join(dir, "missing")
	check = forest.DiskHealthCheck("storage", missing, 0)
	if err := check.Check(t.Context()); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("expected error with missing path, got %v", err)
	}
}
