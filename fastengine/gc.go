package fastengine

import (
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

// Concurrent listeners share one Go runtime. Apply the memory limit before
// raising GOGC, and leave the process-wide setting in place after shutdown.
var memoryLimitMu sync.Mutex

func (e Engine) tuneMemoryLimit(detect func() int64) (container, target int64) {
	if e.DisableAutoMemoryLimit || os.Getenv("GOMEMLIMIT") != "" {
		return 0, 0
	}
	container = detect()
	// Round 90% down to whole bytes without overflowing on large limits.
	target = container/10*9 + container%10*9/10
	if target <= 0 {
		return 0, 0
	}
	memoryLimitMu.Lock()
	defer memoryLimitMu.Unlock()
	if debug.SetMemoryLimit(-1) != math.MaxInt64 {
		return 0, 0 // The application or an earlier listener already set a limit.
	}
	debug.SetMemoryLimit(target)
	return container, target
}

// tuneGC applies Engine.GCPercent and reports the value it set, or zero if it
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
