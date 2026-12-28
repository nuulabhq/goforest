package forest

import (
	"fmt"
	"os"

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
	return gctune.CheckPercent(c.GCPercent)
}

// Engines can supply startup defaults without the framework importing them.
type engineRuntimeSettings interface {
	HTTPRuntimeSettings() (gcPercent int, disableAutoMemoryLimit bool)
}

// Resolve after route selection. A fast engine that fell back to net/http
// must not tune the process. No listener goroutine owns shared settings.
func (c PerformanceConfig) resolve(listeners []preparedListener) (gctune.Config, error) {
	policy := gctune.Config{
		GCPercent: c.GCPercent, MemoryLimit: c.MemoryLimit,
		DisableAutoMemoryLimit: c.DisableAutoMemoryLimit || c == (PerformanceConfig{}),
	}
	if policy.GCPercent == 0 {
		switch c.Profile {
		case ProfileMemory:
			policy.GCPercent = 100
		case ProfileBalanced:
			policy.GCPercent = 400
		case ProfileThroughput:
			policy.GCPercent = 1600
		}
	}
	if policy.GCPercent != 0 {
		return policy, nil
	}

	// A listener that opts out doesn't prevent another from opting in.
	// An explicit percentage wins over an implicit engine default.
	policy.GCPercent = -1
	for _, p := range listeners {
		e, ok := p.engine.(engineRuntimeSettings)
		if !ok {
			continue
		}
		percent, disableLimit := e.HTTPRuntimeSettings()
		if err := gctune.CheckPercent(percent); err != nil {
			return gctune.Config{}, err
		}
		if !disableLimit && !c.DisableAutoMemoryLimit {
			policy.DisableAutoMemoryLimit = false
		}
		if percent > 0 && policy.GCPercent > 0 && policy.GCPercent != percent && os.Getenv("GOGC") == "" {
			return gctune.Config{}, fmt.Errorf("forest: conflicting listener GC percentages %d and %d, set one application target with WithPerformance", policy.GCPercent, percent)
		}
		policy.GCPercent = max(percent, policy.GCPercent)
	}
	return policy, nil
}
