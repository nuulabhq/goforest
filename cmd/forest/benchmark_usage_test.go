package main

import (
	"os"
	"testing"
)

func TestUsagePerCall(t *testing.T) {
	t.Chdir(t.TempDir())
	const first = `{"input_tokens":5,"output_tokens":10,"cached_input_tokens":2}`
	for _, tc := range []struct {
		last      string
		ok, cache bool
	}{
		{first, true, true}, {`{"input_tokens":5,"output_tokens":10}`, true, false},
		{first + first, false, false}, {`{"input_tokens":3,"output_tokens":1,"cached_input_tokens":4}`, false, false},
		{`{"input_tokens":8,"output_tokens":1,"prompt":"private"}`, false, false},
		{`{"input_tokens":-1,"output_tokens":1}`, false, false},
	} {
		if err := os.WriteFile("usage.jsonl", []byte(first+"\n"+tc.last+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		var m benchmarkMeasures
		err := m.importUsage("usage.jsonl")
		if (err == nil) != tc.ok {
			t.Fatal(err, tc)
		}
		if !tc.ok {
			continue
		}
		if *m.InputTokens != 10 || *m.OutputTokens != 20 || *m.ModelCalls != 2 || (m.CachedInputTokens != nil) != tc.cache {
			t.Fatal(m)
		}
		s := benchmarkSummary{}
		s.add([]benchmarkReport{{benchmarkMeasures: m, Passed: true}})
		s.add([]benchmarkReport{{benchmarkMeasures: m, Passed: false}})
		s.finish()
		if *s.OutputPerSolved != 40 || (s.CachedPerSolved != nil) != tc.cache || tc.cache && *s.CachedPerSolved != 8 {
			t.Fatal(s)
		}
	}
}
