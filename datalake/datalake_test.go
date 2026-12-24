package datalake_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/datalake"
	"github.com/nuulabhq/goforest/orm"
)

type metricRow struct {
	ID     int64   `orm:"pk,column:id"`
	Region string  `orm:"column:region"`
	Value  float64 `orm:"column:value"`
}

func (metricRow) TableName() string { return "metrics" }

func TestClickHouseHTTPExecutorWithORM(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-ClickHouse-User") != "analytics" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"meta": []map[string]string{{"name": "id"}, {"name": "region"}, {"name": "value"}},
			"data": [][]any{{1, "us-east", 99.5}, {2, "eu-west", 42.25}},
		})
	}))
	defer srv.Close()

	eng := datalake.OpenClickHouseEngine(datalake.ClickHouseConfig{
		Endpoint: srv.URL,
		Database: "prod",
		Username: "analytics",
		Password: "secret",
	})
	rows, err := orm.Query[metricRow](eng).Where("value > ?", 10).All(context.Background())
	if err != nil || len(rows) != 2 || rows[0].Region != "us-east" || rows[1].Value != 42.25 {
		t.Fatalf("ClickHouse ORM query failed: err=%v rows=%+v", err, rows)
	}
}

func TestSnowflakeRESTAsyncPollingWithORM(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sf-jwt" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"statementHandle":    "stmt-1",
				"statementStatusUrl": "/api/v2/statements/stmt-1",
			})
			return
		}
		polls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resultSetMetaData": map[string]any{
				"rowType": []map[string]string{{"name": "id"}, {"name": "region"}, {"name": "value"}},
			},
			"data": [][]any{{"10", "ap-south", "123.45"}},
		})
	}))
	defer srv.Close()

	eng := datalake.OpenSnowflakeEngine(datalake.SnowflakeConfig{
		Endpoint:     srv.URL,
		Token:        "sf-jwt",
		Warehouse:    "COMPUTE_WH",
		Database:     "ANALYTICS",
		PollInterval: 5 * time.Millisecond,
	})
	row, err := orm.Query[metricRow](eng).First(context.Background())
	if err != nil || row.ID != 10 || row.Region != "ap-south" || polls.Load() != 1 {
		t.Fatalf("Snowflake ORM query failed: err=%v row=%+v polls=%d", err, row, polls.Load())
	}
}

func TestDatabricksSQLPollingWithORM(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"statement_id": "dbx-99",
				"status":       map[string]string{"state": "RUNNING"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"statement_id": "dbx-99",
			"status":       map[string]string{"state": "SUCCEEDED"},
			"manifest": map[string]any{
				"schema": map[string]any{
					"columns": []map[string]string{{"name": "id"}, {"name": "region"}, {"name": "value"}},
				},
			},
			"result": map[string]any{
				"data_array": [][]any{{7, "us-west", 88.0}},
			},
		})
	}))
	defer srv.Close()

	eng := datalake.OpenDatabricksEngine(datalake.DatabricksConfig{
		Host:         srv.URL,
		Token:        "dapi-test",
		WarehouseID:  "wh-1",
		Catalog:      "main",
		Schema:       "lake",
		PollInterval: 5 * time.Millisecond,
	})
	rows, err := orm.Query[metricRow](eng).AsOfVersion("12").All(context.Background())
	if err != nil || len(rows) != 1 || rows[0].ID != 7 || rows[0].Region != "us-west" {
		t.Fatalf("Databricks ORM query failed: err=%v rows=%+v", err, rows)
	}
}

func TestBigQueryRESTWithORM(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/bigquery/v2/projects/my-proj/queries") {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema": map[string]any{
				"fields": []map[string]string{{"name": "id"}, {"name": "region"}, {"name": "value"}},
			},
			"rows": []map[string]any{
				{"f": []map[string]any{{"v": "55"}, {"v": "us-central"}, {"v": "71.5"}}},
			},
		})
	}))
	defer srv.Close()

	eng := datalake.OpenBigQueryEngine(datalake.BigQueryConfig{
		Endpoint:    srv.URL,
		ProjectID:   "my-proj",
		DatasetID:   "warehouse",
		AccessToken: "ya29.test",
	})
	rows, err := orm.Query[metricRow](eng).All(context.Background())
	if err != nil || len(rows) != 1 || rows[0].ID != 55 || rows[0].Value != 71.5 {
		t.Fatalf("BigQuery ORM query failed: err=%v rows=%+v", err, rows)
	}
}

func TestTrinoMultiPageProtocolWithORM(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/statement" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nextUri": srv.URL + "/v1/statement/page2",
				"columns": []map[string]string{{"name": "id"}, {"name": "region"}, {"name": "value"}},
				"data":    [][]any{{1, "east", 10.0}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": [][]any{{2, "west", 20.0}},
		})
	}))
	defer srv.Close()

	eng := datalake.OpenTrinoEngine(datalake.TrinoConfig{
		Endpoint: srv.URL,
		User:     "analyst",
		Catalog:  "iceberg",
		Schema:   "prod",
	})
	rows, err := orm.Query[metricRow](eng).All(context.Background())
	if err != nil || len(rows) != 2 || rows[1].ID != 2 || rows[1].Region != "west" {
		t.Fatalf("Trino ORM query failed: err=%v rows=%+v", err, rows)
	}
}

func TestAWSAthenaSigV4WithORM(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIA") {
			http.Error(w, "missing sigv4", http.StatusForbidden)
			return
		}
		switch r.Header.Get("X-Amz-Target") {
		case "AmazonAthena.StartQueryExecution":
			_ = json.NewEncoder(w).Encode(map[string]string{"QueryExecutionId": "q-123"})
		case "AmazonAthena.GetQueryExecution":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"QueryExecution": map[string]any{
					"Status": map[string]string{"State": "SUCCEEDED"},
				},
			})
		case "AmazonAthena.GetQueryResults":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ResultSet": map[string]any{
					"ResultSetMetadata": map[string]any{
						"ColumnInfo": []map[string]string{{"Name": "id"}, {"Name": "region"}, {"Name": "value"}},
					},
					"Rows": []map[string]any{
						// Athena header row + data row
						{"Data": []map[string]string{{"VarCharValue": "id"}, {"VarCharValue": "region"}, {"VarCharValue": "value"}}},
						{"Data": []map[string]string{{"VarCharValue": "9"}, {"VarCharValue": "us-east-1"}, {"VarCharValue": "33.3"}}},
					},
				},
			})
		}
	}))
	defer srv.Close()

	eng := datalake.OpenAthenaEngine(datalake.AthenaConfig{
		Endpoint:        srv.URL,
		Region:          "us-east-1",
		AccessKeyID:     "AKIATESTKEY",
		SecretAccessKey: "secret-key",
		Database:        "lake_db",
		OutputLocation:  "s3://results/",
		PollInterval:    5 * time.Millisecond,
	})
	rows, err := orm.Query[metricRow](eng).All(context.Background())
	if err != nil || len(rows) != 1 || rows[0].ID != 9 || rows[0].Value != 33.3 {
		t.Fatalf("Athena ORM query failed: err=%v rows=%+v", err, rows)
	}
}

func TestTursoAndCloudflareD1AndIcebergREST(t *testing.T) {
	ctx := context.Background()

	// 1. Turso / libSQL Hrana v2
	tursoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/pipeline" {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{{
				"type": "ok",
				"response": map[string]any{
					"result": map[string]any{
						"cols": []map[string]string{{"name": "id"}, {"name": "region"}, {"name": "value"}},
						"rows": [][]map[string]any{{
							{"type": "integer", "value": "3"},
							{"type": "text", "value": "edge-iad"},
							{"type": "float", "value": 12.5},
						}},
						"affected_row_count": 1,
						"last_insert_rowid":  "3",
					},
				},
			}},
		})
	}))
	defer tursoSrv.Close()

	tursoEng := datalake.OpenTursoEngine(datalake.TursoConfig{URL: tursoSrv.URL, AuthToken: "turso-tok"})
	tRows, err := orm.Query[metricRow](tursoEng).All(ctx)
	if err != nil || len(tRows) != 1 || tRows[0].ID != 3 || tRows[0].Region != "edge-iad" {
		t.Fatalf("Turso ORM query failed: err=%v rows=%+v", err, tRows)
	}

	// 2. Cloudflare D1 REST
	d1Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/d1/database/db-42/query") {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"result": []map[string]any{{
				"results": []map[string]any{{"id": 8, "region": "cf-sjc", "value": 44.5}},
				"meta":    map[string]any{"changes": 1, "last_row_id": 8},
			}},
		})
	}))
	defer d1Srv.Close()

	d1Eng := datalake.OpenCloudflareD1Engine(datalake.CloudflareD1Config{
		Endpoint:   d1Srv.URL,
		AccountID:  "acct-1",
		DatabaseID: "db-42",
		APIToken:   "cf-tok",
	})
	d1Rows, err := orm.Query[metricRow](d1Eng).All(ctx)
	if err != nil || len(d1Rows) != 1 || d1Rows[0].ID != 8 || d1Rows[0].Region != "cf-sjc" {
		t.Fatalf("Cloudflare D1 ORM query failed: err=%v rows=%+v", err, d1Rows)
	}

	// 3. Apache Iceberg REST Catalog
	iceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/namespaces":
			_ = json.NewEncoder(w).Encode(map[string]any{"namespaces": [][]string{{"analytics"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/namespaces/analytics/tables":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"identifiers": []map[string]any{{"namespace": []string{"analytics"}, "name": "events"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/namespaces/analytics/tables/events":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"metadata-location": "s3://lake/analytics/events/metadata/v2.metadata.json",
				"metadata": map[string]any{
					"format-version":      2,
					"table-uuid":          "uuid-1",
					"location":            "s3://lake/analytics/events",
					"current-snapshot-id": 9001,
					"snapshots":           []map[string]any{{"snapshot-id": 9001, "timestamp-ms": 1700000000000}},
				},
			})
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer iceSrv.Close()

	ice := datalake.NewIcebergREST(datalake.IcebergRESTConfig{URI: iceSrv.URL, Token: "ice-tok"})
	ns, err := ice.ListNamespaces(ctx)
	if err != nil || len(ns) != 1 || ns[0][0] != "analytics" {
		t.Fatalf("Iceberg ListNamespaces: err=%v ns=%v", err, ns)
	}
	tbls, err := ice.ListTables(ctx, "analytics")
	if err != nil || len(tbls) != 1 || tbls[0].Name != "events" {
		t.Fatalf("Iceberg ListTables: err=%v tbls=%+v", err, tbls)
	}
	meta, err := ice.LoadTable(ctx, "analytics", "events")
	if err != nil || meta.Metadata.FormatVersion != 2 || meta.Metadata.CurrentSnapshotID != 9001 {
		t.Fatalf("Iceberg LoadTable: err=%v meta=%+v", err, meta)
	}
	if err := ice.DropTable(ctx, "analytics", "events", true); err != nil {
		t.Fatalf("Iceberg DropTable: %v", err)
	}
}
