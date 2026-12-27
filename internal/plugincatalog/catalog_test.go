package plugincatalog

import "testing"

// Every release shipped in the CLI and docs must pass the strict policy.
func TestCatalogSourcePolicy(t *testing.T) {
	bundles, err := Bundles()
	if err != nil || len(bundles) == 0 {
		t.Fatal("missing built-in plugins", err)
	}
	for _, b := range bundles {
		t.Run(b.Manifest.ID, func(t *testing.T) {
			if err := b.Scan().Enforce(true); err != nil {
				t.Fatal(err)
			}
		})
	}
}
