package state

import (
	"sync"
	"testing"
	"time"
)

type sampleData struct {
	Count int    `json:"count"`
	Note  string `json:"note"`
}

func TestStateLifecycleAndSnapshot(t *testing.T) {
	s := New(sampleData{Count: 1, Note: "init"})
	if got := s.Get(); got.Count != 1 || got.Note != "init" {
		t.Fatalf("Get() = %+v", got)
	}

	s.Update(func(d *sampleData) {
		d.Count += 2
		d.Note = "updated"
	})
	if got := s.Get(); got.Count != 3 || got.Note != "updated" {
		t.Fatalf("after Update: %+v", got)
	}

	s.Set(sampleData{Count: 5, Note: "replaced"})
	if d := s.Data(); d.Count != 5 {
		t.Fatalf("Data() = %+v", d)
	}

	// KV operations
	s.SetKV("k1", "v1")
	s.SetKV("k2", 42)
	if v, ok := s.GetKV("k1"); !ok || v != "v1" {
		t.Fatalf("GetKV(k1) = %v, %v", v, ok)
	}
	if len(s.KVKeys()) != 2 {
		t.Fatalf("KVKeys = %v", s.KVKeys())
	}
	s.DeleteKV("k1")
	if _, ok := s.GetKV("k1"); ok {
		t.Fatal("expected k1 deleted")
	}

	// Typed KV helper on State[any]
	anyState := New[any]()
	anyState.SetKV("n", 99)
	if n, ok := GetKVTyped[int](anyState, "n"); !ok || n != 99 {
		t.Fatalf("GetKVTyped[int] = %d, %v", n, ok)
	}
	if _, ok := GetKVTyped[string](anyState, "n"); ok {
		t.Fatal("expected type mismatch to return false")
	}
	if _, ok := GetKVTyped[int](anyState, "missing"); ok {
		t.Fatal("expected missing key to return false")
	}

	// History & metadata
	if s.LastResult() != nil {
		t.Fatal("expected nil LastResult initially")
	}
	s.AddHistory(HistoryEntry{AgentName: "a1", Input: "in1", Output: "out1", Duration: time.Millisecond})
	s.AddHistory(HistoryEntry{AgentName: "a2", Input: "in2", Output: "out2"})
	s.AddHistory(HistoryEntry{AgentName: "a1", Input: "in3", Output: "out3"})

	if s.CallCount() != 3 || len(s.History()) != 3 {
		t.Fatalf("CallCount = %d", s.CallCount())
	}
	if last := s.LastHistory(2); len(last) != 2 || last[0].AgentName != "a2" || last[1].Output != "out3" {
		t.Fatalf("LastHistory(2) = %+v", last)
	}
	if all := s.LastHistory(10); len(all) != 3 {
		t.Fatalf("LastHistory(10) = %d", len(all))
	}
	if last := s.LastResult(); last == nil || last.Output != "out3" {
		t.Fatalf("LastResult = %+v", last)
	}
	if calls := s.AgentCalls("a1"); len(calls) != 2 {
		t.Fatalf("AgentCalls(a1) = %d", len(calls))
	}

	s.SetMeta("env", "test")
	if s.GetMeta("env") != "test" {
		t.Fatalf("GetMeta = %q", s.GetMeta("env"))
	}

	// Snapshot round-trip
	snap, err := s.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	restored := New[sampleData]()
	if err := restored.LoadSnapshot(snap); err != nil {
		t.Fatalf("LoadSnapshot: %v", err)
	}
	if restored.Get().Count != 5 || restored.GetMeta("env") != "test" || restored.CallCount() != 3 {
		t.Fatalf("restored mismatch: data=%+v meta=%q calls=%d", restored.Get(), restored.GetMeta("env"), restored.CallCount())
	}

	s.ClearHistory()
	if s.CallCount() != 0 {
		t.Fatal("expected history cleared")
	}
}

func TestStateConcurrentAccess(t *testing.T) {
	s := New(sampleData{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				s.Update(func(d *sampleData) { d.Count++ })
				s.SetKV("k", id)
				_, _ = s.GetKV("k")
				s.SetMeta("m", "v")
				_ = s.GetMeta("m")
				s.AddHistory(HistoryEntry{AgentName: "worker"})
				_ = s.LastResult()
			}
		}(i)
	}
	wg.Wait()
	if got := s.Get().Count; got != 160 {
		t.Fatalf("Count = %d, want 160", got)
	}
}
