# Execute warehouse queries over HTTP

Follow a Trino statement through two result pages and test the failure path when a warehouse returns an error in a successful HTTP response.

## Understand the execution model

A warehouse can accept a statement long before its rows are available. The executor is responsible for the service's protocol. The ORM sees an [Executor](/reference/orm#Executor) that ultimately yields rows. That common interface conceals meaningful differences.

| Service | What the adapter follows |
| --- | --- |
| Trino | A statement submission followed by `nextUri` links |
| Snowflake | An accepted statement followed by a status request when necessary |
| Databricks SQL | A statement ID and successive execution states |
| ClickHouse | An HTTP result with column metadata and compact rows |

Set a deadline that covers the submission, any waits and the result transfer. A deadline that is adequate for a single HTTP round trip can still expire while fetching later pages.

## Implement a ranked report

Use [OpenTrinoEngine](/reference/datalake#OpenTrinoEngine) with a coordinator endpoint, user, catalog and schema. Assume a `visits` table with `park` and `report_day` columns. For this example `report_day` is a partition key stored as an ISO date string. Keep the value's type consistent with the remote table.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/datalake"
	"github.com/nuulabhq/goforest/orm"
)

type DailyCount struct {
	Park   string
	Visits int64
}

func (DailyCount) TableName() string { return "visits" }

func ReportEngine(endpoint, user, token string) (*orm.Engine, error) {
	if endpoint == "" || user == "" || token == "" {
		return nil, errors.New("missing warehouse configuration")
	}
	return datalake.OpenTrinoEngine(datalake.TrinoConfig{
		Endpoint: endpoint, User: user, Token: token, Catalog: "iceberg", Schema: "parks",
	}), nil
}

func DailyTraffic(ctx context.Context, engine *orm.Engine, day time.Time) ([]DailyCount, error) {
	if day.IsZero() {
		return nil, errors.New("report day required")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return orm.Query[DailyCount](engine).
		Select("park", "COUNT(*) AS visits").
		WhereEq("report_day", day.UTC().Format("2006-01-02")).
		GroupBy("park").OrderBy("visits", orm.Desc).OrderBy("park", orm.Asc).
		Limit(25).All(ctx)
}
```

A successful run returns at most 25 parks ordered by visitor total and then name. The warehouse groups the rows before sending them to the Go service. A window with no matching events returns an empty list. An error while fetching page two returns an error for the entire operation. Do not publish partial rankings as a complete day's results.

## Review what travels over HTTP

The constructor takes a coordinator base URL. Forest adds `/v1/statement`. Trino configuration sets the session headers for user, catalog and schema. A bearer token takes precedence over a configured password. The default user is `forest` when the field is omitted. The application above requires an explicit identity instead.

Check `ToSQL()` for projection and partition constraints during development. The Trino executor then interpolates arguments into the SQL it sends over HTTP. A list of placeholders in the builder preview cannot demonstrate server-side prepared statement behavior. Keep source identifiers, projection expressions and destination settings under application control.

For a repeatable audit, record the selected input and use a [pinned snapshot](/docs/databases-datalakes-nosql/lakehouse) where available. Store the completed report and its input metadata together. A transient retry after a source update should still describe the same reporting day and dataset.

## Reproduce the protocol locally

Save `warehouse_test.go` and run `go test -v warehouse_test.go`. The test endpoint listens on loopback. The first response gives column names and a continuation URI. The next response supplies the final row. Run the same client against a query error to check what the application observes.

```go
package example_test

import (
    "fmt"
    "net/http"
    "net/http/httptest"
    "testing"

    "github.com/nuulabhq/goforest/datalake"
    "github.com/nuulabhq/goforest/orm"
)

type Count struct { Park string }

func TestWarehousePages(t *testing.T) {
    for _, fail := range []bool{false, true} {
        srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
            if r.Header.Get("X-Trino-Catalog") != "iceberg" {
                http.Error(w, "missing catalog", 400)
                return
            }
            if r.URL.Path == "/v1/statement" {
                fmt.Fprintf(w, `{"columns":[{"name":"park"}],"data":[["cedar"]],"nextUri":"http://%s/results/2"}`, r.Host)
                return
            }
            if fail {
                fmt.Fprint(w, `{"error":{"message":"report expired"}}`)
                return
            }
            fmt.Fprint(w, `{"data":[["pine"]]}`)
        }))
        db := datalake.OpenTrinoEngine(datalake.TrinoConfig{
            Endpoint: srv.URL, User: "reporter", Catalog: "iceberg", Schema: "parks",
        })
        rows, err := orm.Query[Count](db).All(t.Context())
        srv.Close()
        if fail {
            if err == nil { t.Fatal("accepted incomplete report") }
            t.Log(err)
            continue
        }
        if err != nil || len(rows) != 2 || rows[1].Park != "pine" {
            t.Fatal(rows, err)
        }
    }
}
```

The first run returns Cedar and Pine in order. The second gets an error despite the last HTTP response carrying status 200. The report is incomplete. Publish it only after checking the returned error. For a report with side effects, keep the previous successful version until the replacement is complete.

## Plan for buffering

The Trino executor accumulates rows across pages in a [ResultSet](/reference/datalake#ResultSet). Calling `Stream` on the query builder still goes through that executor. For large reports, aggregate at the source or use stable time windows and persist progress after each completed window. Test memory consumption with representative row widths. A few large strings can dominate the result size.

## Check back-end capabilities

Interactive transactions on this adapter return [ErrTransactionsUnsupported](/reference/datalake#ErrTransactionsUnsupported). Keep state changes that need a shared transaction on a suitable transactional database. Execute the HTTP test suite from the checkout with `go test ./datalake -run 'TestTrino|TestSnowflake|TestDatabricks|TestClickHouse' -v`. Before rollout, confirm the identity, catalog, SQL dialect and permissions against the real warehouse using a small read-only dataset.
