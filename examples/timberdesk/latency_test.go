package main

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
)

// BenchmarkForestLatency measures the full in-process HTTP path including
// request construction, response recording and, for mixed traffic, SQLite.
// Four workers represent simultaneous callers. Keep at most 64K observations.
func BenchmarkForestLatency(b *testing.B) {
	for _, mixed := range []bool{false, true} {
		name := "Minimal"
		if mixed {
			name = "Mixed"
		}
		b.Run(name, func(b *testing.B) {
			var app *forest.App
			var token string
			paths := []string{"/health"}
			if mixed {
				td, tok, id := setupBenchTimberDesk(b)
				app, token = td.App, tok
				paths = []string{"/health", "/api/v1/tickets/" + id, "/api/v1/tickets?page=1&per_page=10", "/api/v1/tickets/" + id}
			} else {
				app = forest.New(nil)
				b.Cleanup(func() { _ = app.Close(b.Context()) })
			}
			request := func(path string) int {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest("GET", path, nil)
				if token != "" && path != "/health" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				app.ServeHTTP(rec, req)
				return rec.Code
			}
			for _, path := range paths {
				if status := request(path); status != 200 {
					b.Fatalf("warmup %s status %d", path, status)
				}
			}
			const workers = 4
			size := min(b.N, 65536)
			samples := make([]time.Duration, size)
			var failures [workers]int
			var wg sync.WaitGroup
			b.ReportAllocs()
			b.ResetTimer()
			for worker := range workers {
				wg.Go(func() {
					for i := worker; i < b.N; i += workers {
						start := time.Now()
						status := request(paths[(i/workers+worker)%len(paths)])
						if i < size {
							samples[i] = time.Since(start)
						}
						if status != 200 {
							failures[worker]++
						}
					}
				})
			}
			wg.Wait()
			b.StopTimer()
			slices.Sort(samples)
			for _, p := range []int{50, 95, 99} {
				b.ReportMetric(float64(samples[(size*p-1)/100].Nanoseconds()), fmt.Sprintf("p%d-ns", p))
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "requests/s")
			count := 0
			for _, n := range failures {
				count += n
			}
			b.ReportMetric(float64(count), "errors")
			if count != 0 {
				b.Fatalf("%d non-200 responses", count)
			}
		})
	}
}
