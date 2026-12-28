package gctune

import (
	"runtime/debug"
	"testing"
)

func TestGCPercent(t *testing.T) {
	prev := debug.SetGCPercent(goGCPercent)
	t.Cleanup(func() { debug.SetGCPercent(prev) })
	for _, tc := range []struct {
		name          string
		env           string
		app, engine   int
		want, applied int
	}{
		{"default", "", 100, 0, 400, 400},
		{"engine setting", "", 100, 250, 250, 250},
		{"opt out", "", 100, -1, 100, 0},
		{"environment", "150", 150, 0, 150, 0},
		{"environment over engine setting", "150", 150, 250, 150, 0},
		{"collector off in environment", "off", -1, 0, -1, 0},
		{"application setting", "", 60, 0, 60, 0},
		{"collector off in application", "", -1, 0, -1, 0},
		{"engine over application setting", "", 60, 250, 250, 250},
		{"already set", "", 400, 0, 400, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOGC", tc.env)
			debug.SetGCPercent(tc.app)
			applied := tuneGC(tc.engine)
			if got := debug.SetGCPercent(goGCPercent); got != tc.want || applied != tc.applied {
				t.Fatalf("percent %d, reported %d; want %d and %d", got, applied, tc.want, tc.applied)
			}
		})
	}
}
