package version

import (
	"fmt"

	"github.com/fab-oss/foundry/internal/layer"
)

// SupportedBundleRange is the version range of layer bundles this CLI binary
// supports. It is the answer to gaps.md's open question: "Version
// compatibility contract between CLI version and layer bundle version".
//
// We declare here that fab v0.1.x supports any bundle in v0.x.y. When the CLI
// reaches a 1.x release the policy tightens (semver of the CLI tracks the
// bundle's major version). Production releases rewrite this constant via
// build flags so compatibility windows are inspectable without source diving.
const SupportedBundleRange = ">=0.0.0, <1.0.0"

// CheckBundleCompatible reports whether bundleVersion is one this CLI
// supports. Returns nil on compatibility, an explanatory error otherwise.
//
// The CLI calls this from `fab sync` and `fab resolve --check`; agents that
// receive the structured error can act on it (suggest `fab upgrade` to a
// supported version).
func CheckBundleCompatible(bundleVersion string) error {
	if bundleVersion == "" {
		return nil // unspecified — tolerate; the lock file will pin later
	}
	rng, err := layer.ParseRange(SupportedBundleRange)
	if err != nil {
		return fmt.Errorf("internal: invalid SupportedBundleRange %q: %w", SupportedBundleRange, err)
	}
	v, err := layer.ParseSemVer(bundleVersion)
	if err != nil {
		return fmt.Errorf("invalid bundle version %q: %w", bundleVersion, err)
	}
	if !rng.Matches(v) {
		return fmt.Errorf("fab %s does not support bundle %s (required: %s) — upgrade fab or pin a compatible bundle ref",
			Version, bundleVersion, SupportedBundleRange)
	}
	return nil
}
