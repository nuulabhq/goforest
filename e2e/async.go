package e2e

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

/* ───────────────────────── Flake-Free Async Assertions ───────────────────────── */

// Eventually polls cond every interval until it returns nil or timeout expires.
// Essential for testing async queues, durable workflows, webhooks, and event buses
// without fragile time.Sleep calls.
func Eventually(t testing.TB, timeout, interval time.Duration, cond func() error) {
	t.Helper()
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if interval <= 0 {
		interval = 20 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		if err := cond(); err == nil {
			return
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("e2e: Eventually condition failed after %v: %v", timeout, lastErr)
		}
		time.Sleep(interval)
	}
}

// Consistently asserts that cond returns nil repeatedly across the entire duration.
func Consistently(t testing.TB, duration, interval time.Duration, cond func() error) {
	t.Helper()
	if interval <= 0 {
		interval = 25 * time.Millisecond
	}
	deadline := time.Now().Add(duration)
	for {
		if err := cond(); err != nil {
			t.Fatalf("e2e: Consistently violated: %v", err)
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(interval)
	}
}

/* ───────────────────────── Multi-Step E2E Scenarios & Reports ───────────────────────── */

// StepResult records timing and outcome for a single Scenario step.
type StepResult struct {
	Name       string        `json:"name"`
	Passed     bool          `json:"passed"`
	Duration   time.Duration `json:"duration_ns"`
	DurationMs float64       `json:"duration_ms"`
	Error      string        `json:"error,omitempty"`
}

// ScenarioReport summarizes an E2E Scenario execution and can be exported to JSON or JUnit XML.
type ScenarioReport struct {
	Name       string        `json:"name"`
	Passed     bool          `json:"passed"`
	Duration   time.Duration `json:"duration_ns"`
	DurationMs float64       `json:"duration_ms"`
	Steps      []StepResult  `json:"steps"`
}

// Scenario orchestrates a named multi-step user journey with step timings,
// cleanup hooks, and CI-ready JSON / JUnit XML reporting.
type Scenario struct {
	t        testing.TB
	name     string
	steps    []namedStep
	cleanups []func()
}

type namedStep struct {
	name string
	fn   func() error
}

// NewScenario starts building a named E2E user journey.
func NewScenario(t testing.TB, name string) *Scenario {
	return &Scenario{t: t, name: name}
}

// Step adds an ordered step to the scenario.
func (sc *Scenario) Step(name string, fn func() error) *Scenario {
	sc.steps = append(sc.steps, namedStep{name: name, fn: fn})
	return sc
}

// Defer registers a cleanup callback executed in LIFO order after Run finishes.
func (sc *Scenario) Defer(fn func()) *Scenario {
	sc.cleanups = append(sc.cleanups, fn)
	return sc
}

// Run executes every step in order, stopping on first error, and returns a ScenarioReport.
// Fails the test automatically if any step returns an error.
func (sc *Scenario) Run() *ScenarioReport {
	sc.t.Helper()
	defer func() {
		for i := len(sc.cleanups) - 1; i >= 0; i-- {
			sc.cleanups[i]()
		}
	}()

	startAll := time.Now()
	rep := &ScenarioReport{Name: sc.name, Passed: true}

	for _, st := range sc.steps {
		stStart := time.Now()
		err := st.fn()
		dur := time.Since(stStart)
		sr := StepResult{
			Name:       st.name,
			Passed:     err == nil,
			Duration:   dur,
			DurationMs: float64(dur.Microseconds()) / 1000.0,
		}
		if err != nil {
			sr.Error = err.Error()
			rep.Passed = false
			rep.Steps = append(rep.Steps, sr)
			break
		}
		rep.Steps = append(rep.Steps, sr)
	}

	rep.Duration = time.Since(startAll)
	rep.DurationMs = float64(rep.Duration.Microseconds()) / 1000.0
	if !rep.Passed {
		last := rep.Steps[len(rep.Steps)-1]
		sc.t.Fatalf("e2e scenario %q failed at step %q: %s", sc.name, last.Name, last.Error)
	}
	return rep
}

// WriteJSON writes the scenario report to a JSON file.
func (r *ScenarioReport) WriteJSON(path string) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

type junitTestSuite struct {
	XMLName  xml.Name        `xml:"testsuite"`
	Name     string          `xml:"name,attr"`
	Tests    int             `xml:"tests,attr"`
	Failures int             `xml:"failures,attr"`
	Time     string          `xml:"time,attr"`
	Cases    []junitTestCase `xml:"testcase"`
}

type junitTestCase struct {
	Name    string        `xml:"name,attr"`
	Time    string        `xml:"time,attr"`
	Failure *junitFailure `xml:"failure,omitempty"`
}

type junitFailure struct {
	Message string `xml:"message,attr"`
}

// WriteJUnitXML exports the scenario report in CI-standard JUnit XML format.
func (r *ScenarioReport) WriteJUnitXML(path string) error {
	suite := junitTestSuite{
		Name:  r.Name,
		Tests: len(r.Steps),
		Time:  fmt.Sprintf("%.4f", r.Duration.Seconds()),
	}
	for _, st := range r.Steps {
		tc := junitTestCase{
			Name: st.Name,
			Time: fmt.Sprintf("%.4f", st.Duration.Seconds()),
		}
		if !st.Passed {
			suite.Failures++
			tc.Failure = &junitFailure{Message: st.Error}
		}
		suite.Cases = append(suite.Cases, tc)
	}
	raw, err := xml.MarshalIndent(suite, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append([]byte(xml.Header), raw...), 0o644)
}

/* ───────────────────────── Built-In Concurrent Load Smoke Runner ───────────────────────── */

// LoadConfig configures an E2E concurrent smoke/load test.
type LoadConfig struct {
	Concurrency int
	Requests    int
	MaxErrorPct float64       // e.g. 0.0 for zero errors allowed
	MaxP95      time.Duration // optional p95 latency SLA
}

// LoadResult summarizes throughput, error rate, and latency percentiles.
type LoadResult struct {
	TotalRequests int           `json:"total_requests"`
	Succeeded     int           `json:"succeeded"`
	Failed        int           `json:"failed"`
	ErrorPct      float64       `json:"error_pct"`
	Duration      time.Duration `json:"duration_ns"`
	RPS           float64       `json:"rps"`
	P50           time.Duration `json:"p50_ns"`
	P95           time.Duration `json:"p95_ns"`
	P99           time.Duration `json:"p99_ns"`
}

// LoadTest runs cfg.Requests across cfg.Concurrency virtual users executing fn,
// measuring throughput and p50/p95/p99 latency over real TCP, and asserting SLAs.
func (s *Suite) LoadTest(cfg LoadConfig, fn func(workerID, iter int) error) *LoadResult {
	s.t.Helper()
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 5
	}
	if cfg.Requests <= 0 {
		cfg.Requests = 50
	}

	var (
		nextIter atomic.Int64
		failed   atomic.Int64
		mu       sync.Mutex
		durs     = make([]time.Duration, 0, cfg.Requests)
	)

	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < cfg.Concurrency; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for {
				i := int(nextIter.Add(1)) - 1
				if i >= cfg.Requests {
					return
				}
				t0 := time.Now()
				err := fn(workerID, i)
				dt := time.Since(t0)
				if err != nil {
					failed.Add(1)
				}
				mu.Lock()
				durs = append(durs, dt)
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	totalDur := time.Since(start)

	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	failCount := int(failed.Load())
	succCount := cfg.Requests - failCount
	errPct := (float64(failCount) / float64(cfg.Requests)) * 100.0

	res := &LoadResult{
		TotalRequests: cfg.Requests,
		Succeeded:     succCount,
		Failed:        failCount,
		ErrorPct:      errPct,
		Duration:      totalDur,
		RPS:           float64(cfg.Requests) / totalDur.Seconds(),
		P50:           percentile(durs, 0.50),
		P95:           percentile(durs, 0.95),
		P99:           percentile(durs, 0.99),
	}

	if errPct > cfg.MaxErrorPct {
		s.t.Fatalf("e2e LoadTest error rate %.2f%% exceeded max %.2f%% (%d/%d failed)", errPct, cfg.MaxErrorPct, failCount, cfg.Requests)
	}
	if cfg.MaxP95 > 0 && res.P95 > cfg.MaxP95 {
		s.t.Fatalf("e2e LoadTest p95 latency %v exceeded SLA %v", res.P95, cfg.MaxP95)
	}
	return res
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}
