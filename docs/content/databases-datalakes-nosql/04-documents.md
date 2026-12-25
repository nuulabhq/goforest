# Store and query typed documents

Design a collection of trail reports, make replacement writes predictable and check the difference between a missing document and an empty search.

## Choose an identity before picking a store

Use a stable report ID as the collection key. Keep the park ID as a separate field if the application needs to list reports by park. A key lookup answers “what is report r1?” A filtered find answers “which reports belong to Cedar?” Some remote systems can serve the first cheaply while scanning many records for the second.

[Collection](/reference/nosql#Collection) converts Go values to documents. Field names in filters are serialized names, so the example queries `park` even though the Go field is `ParkCode`. When a serialized document has no `id` field, `Put` can populate it from the key. A supplied `id` remains part of the document. Keep the key and field consistent.

## Implement a report service

Map the route's key and the authenticated park into fields inside the service. Accept only the note as editable input. Each write constructs the complete document, so a caller cannot silently supply an inconsistent ID or park through a request body.

```go
package example

import (
	"context"
	"errors"
	"strings"

	"github.com/nuulabhq/goforest/nosql"
)

type Report struct {
	ID       string `json:"id"`
	ParkCode string `json:"park"`
	Note     string `json:"note"`
}

type Reports struct{ collection *nosql.Collection[Report] }

func NewReports(c *nosql.Collection[Report]) *Reports { return &Reports{collection: c} }

func (s *Reports) Put(ctx context.Context, park, id, note string) error {
	note = strings.TrimSpace(note)
	if park == "" || id == "" || note == "" || strings.ContainsAny(park+id, ":/") {
		return errors.New("invalid report or key")
	}
	key := park + ":" + id
	return s.collection.Put(ctx, key, Report{ID: key, ParkCode: park, Note: note})
}

func (s *Reports) List(ctx context.Context, park string, offset int) ([]Report, error) {
	if park == "" || offset < 0 {
		return nil, errors.New("invalid report selection")
	}
	return s.collection.Find(ctx, nosql.Query{
		Filter: map[string]any{"park": park}, SortBy: "id", Offset: offset, Limit: 25,
	})
}
```

The key includes the park code. Two parks can both have a local report called `r1`. Reserving the separator in both components prevents two different key pairs producing the same composite string. Verify your chosen backend accepts this key format. The park filter is still needed for list requests. It depends on the serialized `park` field, independently of the composite key.

## Exercise an edit locally

A worker can construct the same service without a Forest container. In a function returning `([]Report, error)`, use the in-memory adapter for a quick check.

```go
store := nosql.NewMemoryStore()
defer store.Close()
reports := NewReports(nosql.NewCollection[Report](store, "reports"))
if err := reports.Put(ctx,"cedar","r1","open"); err != nil { return nil,err }
if err := reports.Put(ctx,"cedar","r1","closed"); err != nil { return nil,err }
return reports.List(ctx,"cedar",0)
```

Expect one document with ID `cedar:r1` and note `closed`. If another field such as an author is added later, include it in every replacement that should preserve it. Reading, merging and rewriting an existing document can lose concurrent edits. Check the backend's conditional write capabilities before promising conflict detection. For a workflow requiring an explicit revision check, compare [optimistic locking](/docs/orm-data/optimistic-locking).

The example sorts by string ID. Use consistent padding if numeric suffixes must sort numerically. Offset pagination also assumes a stable set. Inserting a row before an already-read page can shift the next offset.

## Budget for DynamoDB scans

With [DynamoDB](/reference/nosql#NewDynamoDB), Forest follows the [Scan continuation key](https://docs.aws.amazon.com/amazondynamodb/latest/APIReference/API_Scan.html) across responses, even when a response has no matches. Without `SortBy`, a query with `Offset: 25, Limit: 25` skips the first 25 matching reports and stops after the next 25 or the end of the table. Each call starts scanning from the beginning, so a large offset or a selective filter can require many reads.

The sorted `List` example scans the whole table and sorts all matches in memory before slicing the page. `Count` also scans the table, keeping a running total. Use a request deadline to bound the work. If a scan fails or the context is canceled, Forest returns an error and discards partial results.

## Test create, replace, list and delete

Save `reports_test.go`, then run `go test -v reports_test.go`. This uses the in-process store. A second write to the same ID replaces the report in this store. The test checks the resulting contents as well as the count.

```go
package example_test

import (
    "errors"
    "testing"

    "github.com/nuulabhq/goforest/nosql"
)

type Report struct {
    ID string `json:"id"`
    ParkCode string `json:"park"`
    Note string `json:"note"`
}

func TestReports(t *testing.T) {
    ctx := t.Context()
    store := nosql.NewMemoryStore()
    defer store.Close()
    reports := nosql.NewCollection[Report](store, "reports")
    for _, item := range []Report{
        {"r1", "cedar", "open"}, {"r2", "pine", "open"}, {"r1", "cedar", "closed"},
    } {
        if err := reports.Put(ctx, item.ID, item); err != nil { t.Fatal(err) }
    }
    filter := map[string]any{"park": "cedar"}
    found, err := reports.Find(ctx, nosql.Query{Filter: filter, SortBy: "id", Limit: 10})
    if err != nil || len(found) != 1 || found[0].Note != "closed" {
        t.Fatal(found, err)
    }
    if err := reports.Delete(ctx, "r1"); err != nil { t.Fatal(err) }
    if _, err := reports.Get(ctx, "r1"); !errors.Is(err, nosql.ErrNotFound) {
        t.Fatal("expected a missing report", err)
    }
    remaining, err := reports.Count(ctx, filter)
    if err != nil || remaining != 0 { t.Fatal(remaining, err) }
}
```

Use a missing key to exercise the application's 404 path. An empty filtered listing is a successful request with no matches. A timeout or a malformed provider response is a different failure. Preserve it when wrapping the error so callers can decide whether retrying makes sense.

## Introduce the collection through DI

Register the store once with [Module](/reference/nosql#Module). Add `nosql.ForCollection[Report]("reports")` to the consuming module's providers. Resolve `*nosql.Collection[Report]` in a service constructor. Give two collections with identical record shapes distinct Go types or explicit wrappers so the container can distinguish them.

## Validate the provider before switching traffic

Replay the test against an isolated remote collection. Check ordering for ties, replacement of omitted fields, visibility immediately after a write, maximum page size and whether count includes documents outside the first page. Test the same fixture with two simultaneous writers before relying on any conflict policy. Check the provider's actual adapter for fields it honors. The common query struct cannot make every backend support the same sort and filter combinations.

See [adapter coverage](/docs/compatibility#document-stores-and-time-series) and run `go test -v ./nosql` in a Forest checkout for HTTP fixtures and the dependency injection example.
