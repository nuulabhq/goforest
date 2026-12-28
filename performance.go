package forest

import (
	"fmt"
	"log/slog"

	"github.com/nuulabhq/goforest/internal/gctune"
)

// PerformanceProfile selects a Go heap growth target for the entire process.
type PerformanceProfile string

const (
	// ProfileAuto keeps the selected engine's policy. It is the default.
	ProfileAuto PerformanceProfile = "auto"
	// ProfileMemory collects more frequently to keep the heap smaller (100%).
	ProfileMemory PerformanceProfile = "memory"
	// ProfileBalanced uses Forest's fast engine default (400%).
	ProfileBalanced PerformanceProfile = "balanced"
	// ProfileThroughput gives short-lived allocations more room (1600%).
	// Set a memory budget and measure the live heap before using this profile.
	ProfileThroughput PerformanceProfile = "throughput"
)

// PerformanceConfig is shared by all listeners, workers and other Go code
// in the process. GOGC and GOMEMLIMIT override their respective settings.
type PerformanceConfig struct {
	// Profile defaults to auto. A memory budget alone preserves the GC policy.
	Profile PerformanceProfile
	// GCPercent overrides the profile if positive. A negative value leaves
	// the current GC percentage alone.
	GCPercent int
	// MemoryLimit is an optional soft budget in bytes for the Go runtime.
	// A smaller existing runtime limit or detected container target wins.
	MemoryLimit int64
	// DisableAutoMemoryLimit skips Linux cgroup detection. By default Forest
	// reserves 10% of the smallest visible hard limit for non-Go memory.
	DisableAutoMemoryLimit bool
}

// WithPerformance applies a process-wide policy at managed server startup,
// after all listeners and engines are ready. Overrides persist after shutdown.
// Use one policy per process. An empty config and ProfileAuto both keep the
// engine defaults. Init and ServeHTTP alone do not tune Go.
func WithPerformance(cfg PerformanceConfig) Option {
	if cfg.Profile == ProfileAuto {
		cfg.Profile = ""
	}
	return func(a *App) { a.performance = cfg }
}

func (c PerformanceConfig) validate() error {
	switch c.Profile {
	case "", ProfileMemory, ProfileBalanced, ProfileThroughput:
	default:
		return fmt.Errorf("forest: unknown performance profile %q (want auto, memory, balanced or throughput)", c.Profile)
	}
	if c.MemoryLimit < 0 {
		return fmt.Errorf("forest: performance memory limit cannot be negative")
	}
	return nil
}

func (c PerformanceConfig) apply(logger *slog.Logger) {
	percent := c.GCPercent
	if percent == 0 {
		switch c.Profile {
		case ProfileMemory:
			percent = 100
		case ProfileThroughput:
			percent = 1600
		case ProfileBalanced:
			percent = 400
		default:
			percent = -1 // A budget alone leaves GC tuning to the selected engine.
		}
	}
	gctune.Config{GCPercent: percent, MemoryLimit: c.MemoryLimit, DisableAutoMemoryLimit: c.DisableAutoMemoryLimit}.Apply(logger, "forest")
}
