package version

import "testing"

func TestDependency(t *testing.T) {
	original := Version
	defer func() { Version = original }()
	for v, want := range map[string]string{"v0.6.0": "0.6.0", "v0.6.0-dev": Release, "dev": Release, "1.02.3": Release, "bad.0.1": Release} {
		Version = v
		if got := Dependency(); got != want {
			t.Errorf("Dependency at %s = %s, want %s", v, got, want)
		}
	}
}
