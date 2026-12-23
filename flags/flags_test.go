package flags_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/flags"
)

func TestFeatureFlagsRolloutsOverridesResolverAndGuard(t *testing.T) {
	ctx := t.Context()
	mgr := flags.NewManager(nil)

	_ = mgr.Define(ctx, flags.Rule{
		Key:        "new-ai",
		RolloutPct: 50,
		AllowKeys:  []string{"vip_user"},
		DenyKeys:   []string{"blocked_user"},
	})
	_ = mgr.Define(ctx, flags.Rule{
		Key: "enterprise-only",
		Resolver: func(_ context.Context, s flags.Subject) (bool, error) {
			return s.Attributes["plan"] == "enterprise", nil
		},
	})

	if !mgr.Active(ctx, "new-ai", flags.Subject{Key: "vip_user"}) {
		t.Fatalf("expected AllowKeys override true")
	}
	if mgr.Active(ctx, "new-ai", flags.Subject{Key: "blocked_user"}) {
		t.Fatalf("expected DenyKeys override false")
	}

	// Deterministic 50% rollout splits 200 users roughly in half
	enabledCount := 0
	for i := 0; i < 200; i++ {
		subj := flags.Subject{Key: fmt.Sprintf("user_%d", i)}
		a := mgr.Active(ctx, "new-ai", subj)
		b := mgr.Active(ctx, "new-ai", subj)
		if a != b {
			t.Fatalf("rollout bucketing must be deterministic for %s", subj.Key)
		}
		if a {
			enabledCount++
		}
	}
	if enabledCount < 60 || enabledCount > 140 {
		t.Fatalf("expected ~100/200 in 50%% rollout, got %d", enabledCount)
	}

	// Dynamic resolver
	if !mgr.Active(ctx, "enterprise-only", flags.Subject{Key: "u1", Attributes: map[string]any{"plan": "enterprise"}}) {
		t.Fatalf("expected enterprise plan active")
	}
	if mgr.Active(ctx, "enterprise-only", flags.Subject{Key: "u2", Attributes: map[string]any{"plan": "free"}}) {
		t.Fatalf("expected free plan inactive")
	}

	// Route Guard via DI Module
	app := forest.New([]*forest.Module{
		flags.Module(mgr),
		forest.NewModule("beta").Controllers(forest.ControllerFunc(func(r *forest.Router) {
			r.GET("/beta", func(c *forest.Ctx) error {
				return c.OK(map[string]bool{"beta": true})
			}).Guards(flags.Guard("new-ai", func(c *forest.Ctx) flags.Subject {
				return flags.Subject{Key: c.Query("uid")}
			}))
		})),
	})
	if err := app.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	vipRec := httptest.NewRecorder()
	app.ServeHTTP(vipRec, httptest.NewRequest(http.MethodGet, "/beta?uid=vip_user", nil))
	if vipRec.Code != 200 {
		t.Fatalf("expected 200 for allowed user, got %d", vipRec.Code)
	}

	blkRec := httptest.NewRecorder()
	app.ServeHTTP(blkRec, httptest.NewRequest(http.MethodGet, "/beta?uid=blocked_user", nil))
	if blkRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for disabled flag, got %d", blkRec.Code)
	}
}
