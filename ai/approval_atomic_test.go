package ai_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/tools"
)

func TestAtomicReview(t *testing.T) {
	for _, disk := range []bool{false, true} {
		dir := t.TempDir()
		mem := ai.NewMemoryApprovalStore()
		open := func() *ai.ApprovalLedger {
			if !disk {
				return ai.NewApprovalLedger(mem)
			}
			f, e := ai.NewFileApprovalStore(dir)
			if e != nil {
				t.Fatal(e)
			}
			return ai.NewApprovalLedger(f)
		}
		ctx := t.Context()
		var effects atomic.Int32
		registry := tools.NewRegistry()
		err := registry.Register(&tools.Tool{Name: "post", Execute: func(ctx context.Context, _ string) (string, error) {
			if key, ok := ai.ApprovalEffectKey(ctx); !ok || !strings.HasSuffix(key, "/1/call-1") {
				t.Error("missing effect key")
			}
			effects.Add(1)
			return "done", nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		model := ai.NewFakeModel().RespondToolCall("call-1", "post", map[string]any{}).RespondText("OK")
		agent := ai.NewToolLoopAgent(ai.ToolLoopConfig{Model: model, Tools: registry}).RequireApproval("post")
		_, rec, err := open().RunOrPropose(ctx, agent, "submit")
		if err != nil {
			t.Fatal(err)
		}
		denied := errors.New("revoked")
		guard := open().WithAuthorizer(func(context.Context, *ai.ApprovalRecord, string, map[string]bool) error { return denied })
		if _, err := guard.Decide(ctx, rec.ID, agent, true, "reviewer"); !errors.Is(err, denied) {
			t.Fatal(err)
		}
		if _, err := open().DecideMany(ctx, rec.ID, agent, map[string]bool{"post": true}, "reviewer", ""); err == nil {
			t.Fatal("accepted tool name")
		}
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 12 {
			ledger := open()
			wg.Go(func() {
				_, err := ledger.DecideVersion(ctx, rec.ID, rec.Version, agent, map[string]bool{"call-1": true}, "reviewer", "")
				if err == nil {
					wins.Add(1)
				} else if !errors.Is(err, ai.ErrApprovalResolved) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		done, err := open().Get(ctx, rec.ID)
		if err != nil || wins.Load() != 1 || effects.Load() != 1 || len(done.Receipts) != 1 || done.Status != ai.ApprovalExecuted {
			t.Fatalf("effects=%d wins=%d record=%+v err=%v", effects.Load(), wins.Load(), done, err)
		}
	}
}

type interrupted struct{ *ai.MemoryApprovalStore }

func (s interrupted) CompareAndSwap(ctx context.Context, expected uint64, next *ai.ApprovalRecord) error {
	if len(next.Receipts) > 0 {
		return errors.New("lost storage after effect")
	}
	return s.MemoryApprovalStore.CompareAndSwap(ctx, expected, next)
}
func TestApprovalReceiptFailureDoesNotReplay(t *testing.T) {
	store := interrupted{ai.NewMemoryApprovalStore()}
	ledger := ai.NewApprovalLedger(store)
	count := 0
	reg := tools.NewRegistry()
	if err := reg.Register(&tools.Tool{Name: "post", Execute: func(context.Context, string) (string, error) { count++; return "ok", nil }}); err != nil {
		t.Fatal(err)
	}
	agent := ai.NewToolLoopAgent(ai.ToolLoopConfig{Model: ai.NewFakeModel().RespondToolCall("id", "post", map[string]any{}).RespondText("OK"), Tools: reg}).RequireApproval("post")
	_, rec, err := ledger.RunOrPropose(t.Context(), agent, "submit")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ledger.Decide(t.Context(), rec.ID, agent, true, "a"); err == nil {
		t.Fatal("lost write unreported")
	}
	after, err := ai.NewApprovalLedger(store).Decide(t.Context(), rec.ID, agent, true, "a")
	if !errors.Is(err, ai.ErrApprovalResolved) || count != 1 || after.Status != ai.ApprovalExecuting {
		t.Fatal(count, after, err)
	}
}
