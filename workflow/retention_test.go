package workflow

import (
	"context"
	"testing"
)

func TestFinishedRunsAreBounded(t *testing.T) {
	e := NewEngine(nil)
	e.SetRetainedRuns(5)
	wf := New("tiny").Step("s", func(context.Context, *State) (any, error) { return 1, nil }).Then().Build()
	e.Register(wf)
	var ids []string
	for i := 0; i < 20; i++ {
		st, err := e.Execute(context.Background(), wf, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, st.ID)
	}
	e.mu.RLock()
	finished, order, done := len(e.finished), len(e.finishedOrder), len(e.doneChans)
	e.mu.RUnlock()
	if finished != 5 || order != 5 || done > 5 {
		t.Fatalf("retained finished=%d order=%d doneChans=%d, want 5", finished, order, done)
	}
	if e.RunExists(context.Background(), ids[0]) {
		t.Fatal("oldest run should be evicted")
	}
	if !e.RunExists(context.Background(), ids[19]) {
		t.Fatal("newest run should be retained")
	}
}
