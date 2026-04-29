package version_test

import (
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/version"
)

func TestCheckBundleCompatibleAcceptsInRangeVersions(t *testing.T) {
	for _, ok := range []string{"0.0.0", "0.5.3", "0.99.99"} {
		if err := version.CheckBundleCompatible(ok); err != nil {
			t.Errorf("expected %s compatible, got %v", ok, err)
		}
	}
}

func TestCheckBundleCompatibleRejectsOutOfRangeVersions(t *testing.T) {
	for _, no := range []string{"1.0.0", "2.5.0"} {
		err := version.CheckBundleCompatible(no)
		if err == nil {
			t.Errorf("expected %s incompatible", no)
			continue
		}
		if !strings.Contains(err.Error(), "upgrade fab") {
			t.Errorf("error message should suggest upgrading fab, got: %v", err)
		}
	}
}

func TestCheckBundleCompatibleEmptyTolerated(t *testing.T) {
	// An empty version (e.g. unspecified in a freshly init'd lock) is tolerated;
	// the lock file resolves the version later.
	if err := version.CheckBundleCompatible(""); err != nil {
		t.Errorf("empty version should be tolerated, got %v", err)
	}
}
