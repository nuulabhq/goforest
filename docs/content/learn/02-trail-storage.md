# Keep trails across application restarts

Give the trail log a storage dependency, prove when two readers share data and switch the running service to Redis while keeping local tests independent.

## Follow the lifetime of one record

Save a trail in the [trail log](/learn), stop the server and start it again. A lookup now returns 404 because `newApp` creates a new memory store each time. Two things identify the original record inside a store. The collection is `trails` and the key is the ID from the URL.

Keep the existing `Trail`, `SaveTrail` and `LookupTrail` types. The route functions accept a typed collection. At startup, the application chooses which [nosql.Store](/reference/nosql#Store) implementation to give that collection.

## Make the store an argument

In your copy of `main.go`, replace the beginning of `newApp` through the line that creates `trails` with the following fragment. Keep the existing list registration, `addTrailRoutes`, `return app` and closing brace. This works with either the original list operation or the [search extension](/docs/learn/trail-search).

```go
func newApp() *forest.App {
	return newAppWithStore(nosql.NewMemoryStore())
}

func newAppWithStore(store nosql.Store) *forest.App {
	app := forest.New(nil, forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Trail log"}))
	trails := nosql.NewCollection[Trail](store, "trails")
```

Run `go test -count=1 ./...`. Tests still call `newApp()` and get a fresh collection every time. The running application will choose a longer-lived store in a moment.

## Test the storage contract

Save this standalone test as `storage_test.go` in an empty directory in your Go module and run `go test -v storage_test.go`. Each reader creates a new collection wrapper. The first one can retrieve the saved value because it uses the same store and collection name as the writer.

```go
package example_test

import (
	"errors"
	"testing"

	"github.com/nuulabhq/goforest/nosql"
)

type Trail struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	KM   int    `json:"km"`
}

func TestTrailStorage(t *testing.T) {
	ctx := t.Context()
	store := nosql.NewMemoryStore()
	writer := nosql.NewCollection[Trail](store, "trails")
	saved := Trail{"ash", "North Loop", 7}
	if err := writer.Put(ctx, saved.ID, saved); err != nil {
		t.Fatal(err)
	}

	reader := nosql.NewCollection[Trail](store, "trails")
	got, err := reader.Get(ctx, "ash")
	if err != nil || got != saved {
		t.Fatalf("read %#v, error %v", got, err)
	}
	for _, other := range []*nosql.Collection[Trail]{
		nosql.NewCollection[Trail](store, "archive"),
		nosql.NewCollection[Trail](nosql.NewMemoryStore(), "trails"),
	} {
		if _, err := other.Get(ctx, "ash"); !errors.Is(err, nosql.ErrNotFound) {
			t.Fatalf("expected independent data, got %v", err)
		}
	}

	saved.KM = 8
	if err := writer.Put(ctx, saved.ID, saved); err != nil {
		t.Fatal(err)
	}
	rows, err := reader.Find(ctx, nosql.Query{})
	if err != nil || len(rows) != 1 || rows[0].KM != 8 {
		t.Fatalf("expected one updated trail, got %v, error %v", rows, err)
	}
}
```

The final check exercises replacement. `Put` writes a complete document at that key. It doesn't merge submitted fields with an old record. Always set `Trail.ID` to the key from the route. If the JSON already contains an `id` field, the collection preserves its value, even if it differs from the key.

## Connect a Redis client

Use an isolated Redis database for this exercise. In `main.go`, add imports for `context`, `os`, `time` and `github.com/redis/go-redis/v9`. Replace the original `main` function with these two functions.

```go
func run() error {
	options, err := redis.ParseURL(os.Getenv("REDIS_URL"))
	if err != nil {
		return err
	}
	client := redis.NewClient(options)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		return err
	}

	store := nosql.NewRedisStore(client, "trail-log:dev:")
	return newAppWithStore(store).Listen("127.0.0.1:8080")
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
```

The explicit ping makes a connection error visible before the service accepts requests. `run` owns the Redis client and closes it when the listener exits. The Redis store's `Close` method leaves the supplied client open.

```bash
go mod tidy
export REDIS_URL=redis://127.0.0.1:6379/0
go run .
```

From another terminal, write a record.

```bash
curl -sS -X PUT http://127.0.0.1:8080/trails/ash \
  -H 'Content-Type: application/json' -d '{"name":"North Loop","km":7}'
```

Stop **only the Go process** with **Ctrl+C** and run `go run .` again in the same shell. Request `curl -i http://127.0.0.1:8080/trails/ash`. You should get 200 with the original data. This proves independence from the Go process lifetime. Recovery after a Redis restart depends on the database's own persistence configuration.

## Investigate a missing trail

[NewRedisStore](/reference/nosql#NewRedisStore) uses a Redis hash per collection. This example writes field `ash` under `trail-log:dev:trails`. The default prefix when omitted is `forest:doc:`. Check the database number, prefix and collection if an application starts normally but cannot see old records. A missing field returns `nosql.ErrNotFound`. Preserve other errors so a connection failure doesn't appear to be a deleted trail.

A direct lookup reads one hash field. Listing calls `HGETALL`, then filters, sorts and pages in Go. A small `limit` reduces the response size while the Redis read still touches the entire collection. Measure list cost with realistic data before growing this into a public catalog.
