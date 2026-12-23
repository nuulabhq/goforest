package workflowkit

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nuulabhq/goforest/postgres"
)

// NewPostgresStore restores a single kit's index and writes mutations through to Postgres.
// As for FileStore, run one active kit per store.
func NewPostgresStore(ctx context.Context, store postgres.Store) (*MemoryStore, error) {
	m := NewMemoryStore()
	for _, kind := range fileKinds {
		err := store.Bucket("kit."+kind).Each(ctx, 0, func(id string, data []byte) error {
			switch kind {
			case "workflows":
				m.workflows[id] = data
			case "runs":
				var r Run
				if err := json.Unmarshal(data, &r); err != nil {
					return err
				}
				m.runs[id] = data
				m.runMeta[id] = runMeta{tenant: r.TenantID, workflow: r.WorkflowID, status: r.Status, started: r.StartedAt}
			case "remotes":
				m.remotes[id] = data
			case "engine":
				m.states[id] = data
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	m.persist = func(kind, id string, data []byte) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		bucket := store.Bucket("kit." + kind)
		if data == nil {
			return bucket.Delete(ctx, id)
		}
		return bucket.Save(ctx, id, data)
	}
	return m, nil
}
