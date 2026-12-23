package gateway

import "testing"

// Sorting by latency/uptime/cost must not dereference missing stats/config.
func TestSortStrategies_MissingStatsDoNotPanic(t *testing.T) {
	for _, s := range []SortStrategy{SortLatency, SortUptime, SortCost} {
		gw := New(Config{Providers: []ProviderConfig{{Name: "openai", APIKey: "k"}, {Name: "anthropic", APIKey: "k"}}})
		gw.mu.Lock()
		delete(gw.stats, "openai")
		gw.mu.Unlock()
		rm := gw.Model("mystery-model", RoutingOptions{Sort: s})
		group := []target{{provider: "openai", model: "m"}, {provider: "ghost", model: "m"}, {provider: "anthropic", model: "m"}}
		gw.mu.RLock()
		rm.sortGroupLocked(group)
		gw.mu.RUnlock()
		if c := rm.Candidates(); len(c) != 2 {
			t.Fatalf("%s: candidates=%v", s, c)
		}
	}
}
