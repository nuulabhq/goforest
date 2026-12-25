# Feature flags and rollouts

Release a new trail map to staff, expand it to a stable percentage of visitors and verify which rule wins when settings conflict.

## Decide who belongs in a rollout

A new map is ready for park staff to try. Some test accounts must keep the old version, and eventually a quarter of visitors should see the new one. Give the feature a stable key and decide what counts as a subject. A visitor ID keeps a person’s experience consistent across devices. A tenant ID keeps all members of an organization in the same group.

[flags.Manager.Active](/reference/flags#Manager.Active) evaluates the rule for one [Subject](/reference/flags#Subject). It uses the subject key for overrides and percentage assignment. Use an identifier from authenticated application state when a decision depends on account membership. Keep the feature decision separate from permission checks for protected operations.

## Roll out a map without changing its URL

Create one manager at startup, then pass it to the code that selects the map. Use a stable account ID supplied by your authentication layer. A new request ID on each visit would move people between versions.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest/flags"
)

const mapKey = "trail-map-v2"

func StartRollout(ctx context.Context, manager *flags.Manager) error {
	return manager.Define(ctx, flags.Rule{
		Key: mapKey, AllowKeys: []string{"staff-7"},
		DenyKeys: []string{"kiosk-2"}, RolloutPct: 25,
	})
}

func MapVersion(ctx context.Context, manager *flags.Manager, userID string) string {
	if userID != "" && manager.Active(ctx, mapKey, flags.Subject{Key: userID}) {
		return "v2"
	}
	return "v1"
}
```

With `flags.NewManager(nil)`, apply the definition once and call `MapVersion` for three accounts. Staff member `staff-7` gets v2, `kiosk-2` stays on v1 and a visitor with no ID receives v1. For other IDs the percentage decides eligibility.

To pause the rollout for everyone, replace the whole rule. Setting only the percentage to zero on a copy that still allows staff leaves those staff members enabled.

```go
if err := manager.Define(ctx, flags.Rule{Key: mapKey}); err != nil {
	return err
}
```

This rule has no custom resolver. A manager that previously registered a resolver keeps it in process memory when you define a replacement rule without one. Account for that resolver when implementing a pause. For a shared store, run rollout changes as a deliberate operation. Reapplying a hard-coded rule whenever a process restarts can overwrite an operator’s pause.

## Verify precedence and a gradual release

Save the test in `map_flags_test.go` and run `go test -run '^TestMapRollout$' -v`. The in-memory manager exercises the same decision logic as a manager backed by a shared rule store. The test checks that increasing the percentage retains every existing participant without requiring a particular number of visitors in a small sample.

```go
package example_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/nuulabhq/goforest/flags"
)

func TestMapRollout(t *testing.T) {
	ctx := context.Background()
	m := flags.NewManager(nil)
	const key = "trail-map-v2"
	rule := flags.Rule{
		Key:        key,
		AllowKeys:  []string{"staff", "restricted"},
		DenyKeys:   []string{"restricted"},
		RolloutPct: 25,
	}
	if err := m.Define(ctx, rule); err != nil {
		t.Fatal(err)
	}
	active := func(id string) bool {
		return m.Active(ctx, key, flags.Subject{Key: id})
	}
	if !active("staff") || active("restricted") || m.Active(ctx, key) {
		t.Fatal("unexpected staff, restricted or anonymous result")
	}
	first := map[string]bool{}
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("visitor-%d", i)
		first[id] = active(id)
		if first[id] != active(id) {
			t.Fatalf("unstable decision for %s", id)
		}
	}
	rule.RolloutPct = 60
	if err := m.Define(ctx, rule); err != nil {
		t.Fatal(err)
	}
	for id, enabled := range first {
		if enabled && !active(id) {
			t.Fatalf("%s lost access when rollout grew", id)
		}
	}
	if err := m.Define(ctx, flags.Rule{Key: key}); err != nil {
		t.Fatal(err)
	}
	if active("staff") || active("visitor-1") {
		t.Fatal("expected rollback for both subjects")
	}
}
```

The denied account also appears in the allow list. Denial wins. Staff see the feature even when the global boolean is false. The anonymous check has no subject key and therefore falls back to `Enabled`. The final write replaces all overrides and the rollout with a disabled rule. This example has no custom resolver.

## Read the evaluation order

| Step | Condition | Result |
| --- | --- | --- |
| 1 | Lookup fails or the key is absent | Disabled. |
| 2 | Nonempty subject key appears in `DenyKeys` | Disabled. |
| 3 | Nonempty subject key appears in `AllowKeys` | Enabled. |
| 4 | A resolver returns without error | Use its boolean, including false. |
| 5 | Positive `RolloutPct` and nonempty subject key | Compare the stable bucket with the configured percentage. |
| 6 | No earlier decision | Use `Enabled`. |

The bucket is derived from both the flag key and the subject key and ranges from zero through 99. A rollout of 25 admits buckets below 25. Renaming the flag or changing subject formats can reshuffle participants. At 100 every keyed subject reaching that step qualifies. A percentage of zero skips the check, so `Enabled: true` would still enable the feature.

## Store rules and register resolvers

[NewManager](/reference/flags#NewManager) uses an in-memory store when passed nil. [NewRedisStore](/reference/flags#NewRedisStore) stores serialized rules in a Redis hash named `forest:flags` by default. Select another hash when environments share a Redis deployment.

A [Rule](/reference/flags#Rule) can have a resolver that checks attributes such as plan or park membership. A resolver error falls through to percentage or global evaluation. Log errors inside the resolver if that fallback matters. Resolver functions stay in the manager’s memory and are excluded from JSON. Register them on every process. Defining a rule with a nil resolver does not clear a previously registered manager resolver for that key. For a complete rollback, account for existing overrides and replace that resolver explicitly or rebuild the manager.

## Check a route that returns 404

Import [flags.Module](/reference/flags#Module) with the configured manager. Add [flags.Guard](/reference/flags#Guard) to the route with a function that extracts the intended subject. Without that function the guard evaluates an empty subject. It returns 404 if the manager cannot be injected or if the feature is disabled. Check both the provider and the evaluated subject before debugging route registration.

[SetEnabled](/reference/flags#Manager.SetEnabled) changes only the fallback boolean. Inspect the higher-priority entries when toggling it seems ineffective. Include the feature variant in any [shared cache key](/docs/batteries-ecosystem/cache). See the [feature flag service](/examples/07_feature_flag_service) and exercise the repository’s guard and resolver checks.

```bash
go test -count=1 -v ./flags -run '^TestFeatureFlagsRolloutsOverridesResolverAndGuard$'
```
