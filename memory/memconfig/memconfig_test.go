package memconfig_test

import (
	"context"
	"testing"

	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/memory/mem0"
	"github.com/nuulabhq/goforest/memory/memconfig"
)

func TestOpen(t *testing.T) {
	ctx := context.Background()
	t.Setenv("FOREST_MEMORY_BACKEND", "")
	t.Setenv("FOREST_MEMORY_STORE", "file")
	t.Setenv("FOREST_MEMORY_DIR", t.TempDir())
	t.Setenv("FOREST_MEMORY_DIMENSIONS", "1536")
	t.Setenv("DATABASE_URL", "postgres://example")
	o, err := memconfig.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if o.Dimensions != 1536 || o.DatabaseURL != "postgres://example" {
		t.Fatalf("options: %+v", o)
	}
	m, closeFn, err := memconfig.Open(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	e, ok := m.(*memory.Engine)
	if !ok {
		t.Fatalf("got %T", m)
	}
	if _, ok := e.Store().(*memory.FileStore); !ok {
		t.Fatalf("store %T", e.Store())
	}

	m, _, err = memconfig.Open(ctx, memconfig.Options{Backend: "mem0", Mem0URL: "http://localhost:8888"})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := m.(*mem0.Client); !ok || c.Platform() {
		t.Fatalf("mem0: %T", m)
	}
	if _, _, err := memconfig.Open(ctx, memconfig.Options{Backend: "mem0"}); err == nil {
		t.Fatal("platform without key must fail")
	}
	if _, _, err := memconfig.Open(ctx, memconfig.Options{Store: "postgres"}); err == nil {
		t.Fatal("postgres without URL must fail")
	}
	if _, _, err := memconfig.Open(ctx, memconfig.Options{Store: "redis"}); err == nil {
		t.Fatal("unknown store must fail")
	}
	t.Setenv("FOREST_MEMORY_DIMENSIONS", "x")
	if _, err := memconfig.FromEnv(); err == nil {
		t.Fatal("bad dimensions must fail")
	}
}
