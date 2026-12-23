package wsmem_test

import (
	"context"
	"testing"

	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/memory/wsmem"
	"github.com/nuulabhq/goforest/workspace"
)

func TestProvider(t *testing.T) {
	ctx := context.Background()
	m := memory.New(memory.Config{})
	p := wsmem.New(m, wsmem.Options{})
	alice := workspace.ByPrincipal("alice")

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.Save(ctx, "prefs", alice, "editor", "Uses Vim keybindings"))
	must(p.Save(ctx, "prefs", alice, "tz", "Timezone is Europe/Lisbon"))
	must(p.Save(ctx, "prefs", workspace.ByPrincipal("bob"), "editor", "Uses Emacs"))
	must(p.Save(ctx, "prefs", alice, "editor", "Uses Helix")) // replaces, keeps history

	got, err := p.Recall(ctx, "prefs", alice, "which editor keybindings")
	must(err)
	if len(got) == 0 || got[0].Key != "editor" || got[0].Value != "Uses Helix" {
		t.Fatalf("recall: %+v", got)
	}
	all, err := p.Recall(ctx, "prefs", alice, "")
	must(err)
	if len(all) != 2 {
		t.Fatalf("all: %+v", all)
	}
	none, err := p.Recall(ctx, "prefs", alice, "zzz")
	must(err)
	if len(none) != 2 {
		t.Fatalf("fallback to all entries: %+v", none)
	}
	other, _ := p.Recall(ctx, "other-slot", alice, "")
	if len(other) != 0 {
		t.Fatalf("slots must be isolated: %+v", other)
	}

	items, _ := m.List(ctx, memory.ListRequest{Scope: memory.Scope{UserID: "alice", Namespace: "workspace:prefs"}, Filters: map[string]any{"key": "editor"}})
	if len(items) != 1 {
		t.Fatalf("items: %+v", items)
	}
	hist, _ := m.History(ctx, items[0].ID)
	if len(hist) != 2 {
		t.Fatalf("history: %+v", hist)
	}

	must(p.Remove(ctx, "prefs", alice, "editor"))
	must(p.Remove(ctx, "prefs", alice, "missing"))
	all, _ = p.Recall(ctx, "prefs", alice, "")
	if len(all) != 1 || all[0].Key != "tz" {
		t.Fatalf("after remove: %+v", all)
	}
	bob, _ := p.Recall(ctx, "prefs", workspace.ByPrincipal("bob"), "")
	if len(bob) != 1 || bob[0].Value != "Uses Emacs" {
		t.Fatalf("bob: %+v", bob)
	}
}
