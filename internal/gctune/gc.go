// Package gctune configures the shared Go runtime at server startup.
package gctune

import (
	"fmt"
	"log/slog"
	"math"
	"os"
	"runtime/debug"
	"runtime/metrics"
	"sync"
)

const (
	goGCPercent      = 100 // the runtime's own default
	defaultGCPercent = 400
)

type Config struct {
	GCPercent              int
	MemoryLimit            int64
	DisableAutoMemoryLimit bool
}

// CheckPercent prevents a positive override from wrapping to a negative
// int32 in debug.SetGCPercent, which would disable percentage-based GC.
func CheckPercent(percent int) error {
	if percent > math.MaxInt32 {
		return fmt.Errorf("forest: GCPercent must not exceed %d", math.MaxInt32)
	}
	return nil
}

// Concurrent listeners share one runtime. Set the memory limit before raising
// GOGC. Keep user-supplied logging callbacks outside the critical section.
var mu sync.Mutex

func (c Config) Apply(log *slog.Logger, source string) {
	if c.GCPercent < 0 && c.DisableAutoMemoryLimit && c.MemoryLimit == 0 {
		return
	}
	mu.Lock()
	container, target := c.tuneMemoryLimit(ContainerMemoryLimit)
	percent := tuneGC(c.GCPercent)
	mu.Unlock()
	if target != 0 {
		log.Info(source+": Go memory limit set", "memory_limit_bytes", target, "cgroup_limit_bytes", container)
	}
	if percent != 0 {
		log.Info(source+": garbage collector target set", "gc_percent", percent)
	}
}

func (c Config) tuneMemoryLimit(detect func() int64) (container, target int64) {
	if os.Getenv("GOMEMLIMIT") != "" {
		return 0, 0
	}
	target = c.MemoryLimit
	if !c.DisableAutoMemoryLimit {
		container = detect()
		// Round 90% down to whole bytes without overflowing on large limits.
		ceiling := container/10*9 + container%10*9/10
		if ceiling > 0 && (target == 0 || ceiling < target) {
			target = ceiling
		}
	}
	if target <= 0 {
		return 0, 0
	}
	// Auto-detection alone preserves an existing runtime target. An explicit
	// budget can tighten it, but may never raise a stricter application limit.
	current := debug.SetMemoryLimit(-1)
	if current <= target || (c.MemoryLimit == 0 && current != math.MaxInt64) {
		return 0, 0
	}
	debug.SetMemoryLimit(target)
	return container, target
}

// tuneGC applies Config.GCPercent and reports the value it set, or zero if it
// left the runtime alone. GOGC in the environment always wins, so whoever
// deploys the process keeps control.
func tuneGC(percent int) int {
	if percent < 0 || os.Getenv("GOGC") != "" {
		return 0
	}
	sample := []metrics.Sample{{Name: "/gc/gogc:percent"}}
	metrics.Read(sample)
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	current := sample[0].Value.Uint64()
	if percent == 0 {
		if current != goGCPercent {
			return 0 // the application already chose a value
		}
		percent = defaultGCPercent
	}
	if current == uint64(percent) {
		return 0
	}
	debug.SetGCPercent(percent)
	return percent
}
