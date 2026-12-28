package forest_test

import (
	"math"
	"net/http"
	"runtime/debug"
	"runtime/metrics"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

// Run serially. Listeners share both settings with the rest of the process.
func setPerformanceRuntime(t *testing.T, gc int, limit int64) {
	t.Helper()
	t.Setenv("GOGC", "")
	t.Setenv("GOMEMLIMIT", "")
	oldGC, oldLimit := debug.SetGCPercent(gc), debug.SetMemoryLimit(limit)
	t.Cleanup(func() {
		debug.SetMemoryLimit(oldLimit)
		debug.SetGCPercent(oldGC)
	})
}

func checkPerformanceRuntime(t *testing.T, gc int, limit int64) {
	t.Helper()
	s := []metrics.Sample{{Name: "/gc/gogc:percent"}}
	metrics.Read(s)
	if got, mem := s[0].Value.Uint64(), debug.SetMemoryLimit(-1); got != uint64(gc) || mem != limit {
		t.Fatalf("GC percent and memory limit = %d, %d, want %d, %d", got, mem, gc, limit)
	}
}

func TestPerformanceProfiles(t *testing.T) {
	const initial = 512 << 20
	const target = 128 << 20
	for _, tt := range []struct {
		name          string
		profile       forest.PerformanceProfile
		override      int
		envGC, envMem string
		limit         int64
		wantGC        int
		wantLimit     int64
	}{
		{"memory", forest.ProfileMemory, 0, "", "", target, 100, target},
		{"balanced", forest.ProfileBalanced, 0, "", "", target, 400, target},
		{"throughput", forest.ProfileThroughput, 0, "", "", target, 1600, target},
		{"budget only", "", 0, "", "", target, 175, target},
		{"explicit auto with budget", forest.ProfileAuto, 0, "", "", target, 175, target},
		{"override", forest.ProfileMemory, 250, "", "", target, 250, target},
		{"preserve GC", forest.ProfileThroughput, -1, "", "", target, 175, target},
		{"preserve tighter limit", forest.ProfileMemory, 0, "", "", 2 * initial, 100, initial},
		{"GOGC only", forest.ProfileThroughput, 250, "175", "", target, 175, target},
		{"GOMEMLIMIT only", forest.ProfileThroughput, 0, "", "512MiB", target, 1600, initial},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setPerformanceRuntime(t, 175, initial)
			t.Setenv("GOGC", tt.envGC)
			t.Setenv("GOMEMLIMIT", tt.envMem)
			app := forest.New(nil, forest.WithLogger(discardLogger()), forest.WithPerformance(forest.PerformanceConfig{
				Profile: tt.profile, GCPercent: tt.override, MemoryLimit: tt.limit, DisableAutoMemoryLimit: true,
			}))
			checkPerformanceRuntime(t, 175, initial)
			if err := app.Init(t.Context()); err != nil {
				t.Fatal(err)
			}
			checkPerformanceRuntime(t, 175, initial)
			startModes(t, app, forest.ListenerConfig{})
			checkPerformanceRuntime(t, tt.wantGC, tt.wantLimit)
		})
	}
}

func TestPerformanceUnconfigured(t *testing.T) {
	const limit = 512 << 20
	for _, tt := range []struct {
		name string
		opts []forest.Option
	}{
		{"absent", nil},
		{"auto", []forest.Option{forest.WithPerformance(forest.PerformanceConfig{Profile: forest.ProfileAuto})}},
		{"empty", []forest.Option{forest.WithPerformance(forest.PerformanceConfig{})}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setPerformanceRuntime(t, 100, limit)
			info := startModes(t, forest.New(nil, tt.opts...), forest.ListenerConfig{})[0]
			if info.Engine != "net/http" || info.EngineReason != "auto: no buffered engine supplied" {
				t.Fatalf("expected auto to select the standard engine: %+v", info)
			}
			checkPerformanceRuntime(t, 100, limit)
			ls := startModes(t, forest.New(nil, tt.opts...), forest.ListenerConfig{Engine: fastengine.New()})
			modeRequest(t, ls[0], "GET", "/health", 200)
			checkPerformanceRuntime(t, 400, limit)
		})
	}
}

func TestPerformanceAutoWithFastEngineBudget(t *testing.T) {
	const limit = 128 << 20
	setPerformanceRuntime(t, 100, 512<<20)
	app := forest.New(nil, forest.WithHTTPMode("", fastengine.New()), forest.WithPerformance(forest.PerformanceConfig{
		Profile: forest.ProfileAuto, MemoryLimit: limit, DisableAutoMemoryLimit: true,
	}))
	ls := startModes(t, app, forest.ListenerConfig{})
	modeRequest(t, ls[0], "GET", "/health", 200)
	checkPerformanceRuntime(t, 400, limit)
}

func TestPerformanceMixedListeners(t *testing.T) {
	const initial, target = 512 << 20, 128 << 20
	setPerformanceRuntime(t, 100, initial)
	fast := &fastengine.Engine{GCPercent: 225}
	app := forest.New(nil, forest.WithLogger(discardLogger()), forest.WithHTTPMode(forest.HTTPAuto, fast),
		forest.WithPerformance(forest.PerformanceConfig{
			Profile: forest.ProfileThroughput, MemoryLimit: target, DisableAutoMemoryLimit: true,
		}))
	// Fail the second bind after startup has prepared the first listener.
	if h, err := app.Start(t.Context(), forest.ListenerConfig{Addr: "127.0.0.1:0"}, forest.ListenerConfig{Addr: "127.0.0.1:65536"}); err == nil {
		_ = h.Shutdown(t.Context())
		t.Fatal("invalid port accepted")
	}
	checkPerformanceRuntime(t, 100, initial)
	t.Run("retry", func(t *testing.T) {
		ls := startModes(t, app, forest.ListenerConfig{Mode: forest.HTTPDefault}, forest.ListenerConfig{})
		for i, want := range []string{"net/http", "*fastengine.Engine"} {
			if ls[i].Engine != want {
				t.Fatalf("listener %d selected %q, want %q", i, ls[i].Engine, want)
			}
			modeRequest(t, ls[i], "GET", "/health", 200)
			checkPerformanceRuntime(t, 1600, target)
		}
	})
	// startModes has drained both listeners. Shutdown leaves process tuning in place.
	checkPerformanceRuntime(t, 1600, target)
	if fast.GCPercent != 225 || fast.DisableAutoMemoryLimit {
		t.Fatal("application modified caller's engine")
	}
}

func TestPerformanceRejectsGCOverflow(t *testing.T) {
	if math.MaxInt == math.MaxInt32 {
		t.Skip("GCPercent already fits in int32")
	}
	percent := math.MaxInt32
	percent++
	app := forest.New(nil, forest.WithPerformance(forest.PerformanceConfig{GCPercent: percent}))
	if err := app.Init(t.Context()); err == nil {
		t.Fatal("accepted overflowing GCPercent at application startup")
	}
	engine := fastengine.Engine{GCPercent: percent}
	if _, err := engine.NewServer(forest.HTTPServerConfig{Handler: http.NotFoundHandler()}); err == nil {
		t.Fatal("accepted overflowing GCPercent at engine startup")
	}
}

func TestPerformanceValidation(t *testing.T) {
	setPerformanceRuntime(t, 175, 512<<20)
	for _, cfg := range []forest.PerformanceConfig{{Profile: "unknown"}, {MemoryLimit: -1}} {
		app := forest.New(nil, forest.WithPerformance(cfg))
		if err := app.Init(t.Context()); err == nil {
			t.Errorf("Init accepted %+v", cfg)
		}
		checkPerformanceRuntime(t, 175, 512<<20)
	}
}

func TestAutoProfileResolvesFastListenerDefaults(t *testing.T) {
	const limit = 512 << 20
	for _, order := range [][2]int{{100, 0}, {0, 100}} {
		setPerformanceRuntime(t, 175, limit)
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		ls := startModes(t, app, forest.ListenerConfig{Engine: &fastengine.Engine{GCPercent: order[0]}}, forest.ListenerConfig{Engine: &fastengine.Engine{GCPercent: order[1]}})
		// Both listeners must see a single target even before their first request.
		checkPerformanceRuntime(t, 100, limit)
		for _, ln := range ls {
			modeRequest(t, ln, "GET", "/health", 200)
			checkPerformanceRuntime(t, 100, limit)
		}
	}
}

func TestPerformanceConflictingListeners(t *testing.T) {
	const limit = 512 << 20
	setPerformanceRuntime(t, 175, limit)
	listeners := []forest.ListenerConfig{
		{Addr: "127.0.0.1:0", Engine: &fastengine.Engine{GCPercent: 100}},
		{Addr: "127.0.0.1:0", Engine: &fastengine.Engine{GCPercent: 300}},
	}
	app := forest.New(nil)
	if h, err := app.Start(t.Context(), listeners...); err == nil {
		h.Shutdown(t.Context())
		t.Fatal("accepted conflicting process-wide settings")
	}
	checkPerformanceRuntime(t, 175, limit)
	startModes(t, forest.New(nil, forest.WithPerformance(forest.PerformanceConfig{Profile: forest.ProfileBalanced, DisableAutoMemoryLimit: true})), listeners...)
	checkPerformanceRuntime(t, 400, limit)
	t.Setenv("GOGC", "400")
	startModes(t, app, listeners...)
	checkPerformanceRuntime(t, 400, limit)
}

func TestAutoPerformanceIgnoresUnusedFastEngine(t *testing.T) {
	const limit = 512 << 20
	setPerformanceRuntime(t, 100, limit)
	app := forest.New(nil, forest.WithHTTPMode("", &fastengine.Engine{GCPercent: 200}))
	app.Router().GET("/stream", func(c *forest.Ctx) error { return c.Text(200, "stream") })
	ln := startModes(t, app, forest.ListenerConfig{})[0]
	if ln.Engine != "net/http" {
		t.Fatalf("unexpected engine %s", ln.Engine)
	}
	checkPerformanceRuntime(t, 100, limit)
}
