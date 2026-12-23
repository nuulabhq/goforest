package memtools_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp/toolhub"
	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/memory/memtools"
	"github.com/nuulabhq/goforest/tools"
)

var ctx = context.Background()

func TestHubTools(t *testing.T) {
	m := memory.New(memory.Config{})
	hub := toolhub.New()
	if err := hub.Add(memtools.New(m, memtools.Config{})); err != nil {
		t.Fatal(err)
	}
	list, err := hub.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]toolhub.ToolInfo{}
	for _, ti := range list {
		names[ti.Name] = ti
		if !json.Valid(ti.InputSchema) {
			t.Fatalf("%s: invalid schema", ti.Name)
		}
	}
	for _, n := range memtools.Names() {
		if _, ok := names["memory."+n]; !ok {
			t.Fatalf("missing tool %s in %v", n, names)
		}
	}
	if !names["memory.memory_search"].ReadOnly || !names["memory.memory_delete"].Destructive {
		t.Fatal("annotations")
	}

	call := func(name, args string) json.RawMessage {
		t.Helper()
		out, err := hub.Call(ctx, "memory."+name, json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return out
	}
	var added memory.AddResult
	json.Unmarshal(call("memory_add", `{"text":"Uses Neovim","user_id":"u1","categories":["tech"]}`), &added)
	if len(added.Results) != 1 {
		t.Fatalf("add: %+v", added)
	}
	id := added.Results[0].ID
	var hits struct{ Results []memory.Hit }
	json.Unmarshal(call("memory_search", `{"query":"neovim editor","user_id":"u1"}`), &hits)
	if len(hits.Results) != 1 || hits.Results[0].ID != id {
		t.Fatalf("search: %+v", hits)
	}
	call("memory_update", `{"id":"`+id+`","text":"Uses Helix"}`)
	var hist struct{ Results []memory.Event }
	json.Unmarshal(call("memory_history", `{"id":"`+id+`"}`), &hist)
	if len(hist.Results) != 2 {
		t.Fatalf("history: %+v", hist)
	}
	var items struct{ Results []memory.Item }
	json.Unmarshal(call("memory_list", `{"user_id":"u1","as_of":"2000-01-01"}`), &items)
	if len(items.Results) != 0 {
		t.Fatalf("as_of list: %+v", items)
	}
	call("memory_delete", `{"id":"`+id+`"}`)
	if _, err := hub.Call(ctx, "memory.memory_search", json.RawMessage(`{"query":""}`)); !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("empty query: %v", err)
	}
}

func TestLockedScopeAndReadOnly(t *testing.T) {
	m := memory.New(memory.Config{})
	bob, _ := m.Add(ctx, memory.AddRequest{Text: "Bob's secret", Scope: memory.Scope{UserID: "bob"}})
	p := memtools.New(m, memtools.Config{Name: "mem", Scope: memory.Scope{UserID: "alice"}, LockScope: true})

	// Arguments cannot escape the locked user.
	out, err := p.Call(ctx, "memory_add", json.RawMessage(`{"text":"Alice likes jazz","user_id":"bob"}`))
	if err != nil {
		t.Fatal(err)
	}
	var res memory.AddResult
	json.Unmarshal(out, &res)
	it, _ := m.Get(ctx, res.Results[0].ID)
	if it.UserID != "alice" {
		t.Fatalf("locked scope overridden: %+v", it)
	}
	out, _ = p.Call(ctx, "memory_search", json.RawMessage(`{"query":"secret","user_id":"bob"}`))
	if strings.Contains(string(out), "secret") {
		t.Fatalf("leaked other user's memory: %s", out)
	}
	if _, err := p.Call(ctx, "memory_delete", json.RawMessage(`{"id":"`+bob.Results[0].ID+`"}`)); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("delete outside scope: %v", err)
	}

	ro := memtools.New(m, memtools.Config{ReadOnly: true})
	tl, _ := ro.Tools(ctx)
	for _, ti := range tl {
		if !ti.ReadOnly {
			t.Fatalf("read-only provider exposes %s", ti.Name)
		}
	}
}

func TestAgentRegistryTools(t *testing.T) {
	m := memory.New(memory.Config{})
	reg := tools.NewRegistry()
	if err := memtools.Register(reg, m, memtools.Config{Scope: memory.Scope{UserID: "u"}, LockScope: true}); err != nil {
		t.Fatal(err)
	}
	add, ok := reg.Get("memory_add")
	if !ok || add.Parameters.Type != "object" || add.Parameters.Properties["text"].Type != "string" {
		t.Fatalf("tool: %+v", add)
	}
	if _, err := add.Execute(ctx, `{"text":"Prefers metric units"}`); err != nil {
		t.Fatal(err)
	}
	search, _ := reg.Get("memory_search")
	out, err := search.Execute(ctx, `{"query":"units"}`)
	if err != nil || !strings.Contains(out, "Prefers metric units") {
		t.Fatalf("search: %v %s", err, out)
	}
}
