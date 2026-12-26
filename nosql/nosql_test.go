package nosql_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/nosql"
)

type productDoc struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Category string  `json:"category"`
	Price    float64 `json:"price"`
}

func TestMemoryStoreCollectionAndDIModule(t *testing.T) {
	ctx := context.Background()
	app, err := forest.CreateApplicationContext(ctx, []*forest.Module{
		nosql.Module(nosql.NewMemoryStore()),
		forest.NewModule("catalog").Providers(nosql.ForCollection[productDoc]("products")),
	})
	if err != nil {
		t.Fatalf("CreateApplicationContext: %v", err)
	}
	defer app.Close(ctx)

	col, err := forest.Resolve[*nosql.Collection[productDoc]](app.Container())
	if err != nil {
		t.Fatalf("Resolve Collection: %v", err)
	}

	_ = col.Put(ctx, "p1", productDoc{ID: "p1", Name: "Axe", Category: "tools", Price: 49.5})
	_ = col.Put(ctx, "p2", productDoc{ID: "p2", Name: "Saw", Category: "tools", Price: 79.0})
	_ = col.Put(ctx, "p3", productDoc{ID: "p3", Name: "Flannel", Category: "apparel", Price: 35.0})

	got, err := col.Get(ctx, "p1")
	if err != nil || got.Name != "Axe" {
		t.Fatalf("Get p1 failed: err=%v got=%+v", err, got)
	}

	toolsList, err := col.Find(ctx, nosql.Query{
		Filter:   map[string]any{"category": "tools"},
		SortBy:   "name",
		SortDesc: true,
	})
	if err != nil || len(toolsList) != 2 || toolsList[0].Name != "Saw" {
		t.Fatalf("Find tools failed: err=%v list=%+v", err, toolsList)
	}

	cnt, err := col.Count(ctx, map[string]any{"category": "tools"})
	if err != nil || cnt != 2 {
		t.Fatalf("Count failed: err=%v cnt=%d", err, cnt)
	}

	_ = col.Delete(ctx, "p1")
	if _, err := col.Get(ctx, "p1"); !errors.Is(err, nosql.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after Delete, got %v", err)
	}
}

func TestDynamoDBElasticsearchFirestoreCouchDBMongoInflux(t *testing.T) {
	ctx := context.Background()

	// 1. AWS DynamoDB SigV4
	dynSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256") {
			http.Error(w, "missing sigv4", http.StatusForbidden)
			return
		}
		switch r.Header.Get("X-Amz-Target") {
		case "DynamoDB_20120810.PutItem", "DynamoDB_20120810.DeleteItem":
			_, _ = w.Write([]byte(`{}`))
		case "DynamoDB_20120810.GetItem":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Item": map[string]any{
					"id":   map[string]any{"S": "p1"},
					"name": map[string]any{"S": "Axe"},
				},
			})
		case "DynamoDB_20120810.Scan":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{{
					"id":   map[string]any{"S": "p1"},
					"name": map[string]any{"S": "Axe"},
				}},
			})
		}
	}))
	defer dynSrv.Close()
	dyn := nosql.NewDynamoDB(nosql.DynamoDBConfig{Endpoint: dynSrv.URL, Region: "us-east-1", AccessKeyID: "AKIA", SecretAccessKey: "SECRET"})
	if err := dyn.Put(ctx, "products", "p1", nosql.Document{"name": "Axe"}); err != nil {
		t.Fatalf("DynamoDB Put: %v", err)
	}
	if doc, err := dyn.Get(ctx, "products", "p1"); err != nil || doc["name"] != "Axe" {
		t.Fatalf("DynamoDB Get: err=%v doc=%v", err, doc)
	}

	// 2. Elasticsearch / OpenSearch
	esSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut:
			_, _ = w.Write([]byte(`{"result":"created"}`))
		case r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"found": true, "_source": map[string]any{"id": "e1", "name": "Cedar"}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/_search"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hits": map[string]any{"hits": []map[string]any{{"_source": map[string]any{"id": "e1", "name": "Cedar"}}}},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/_count"):
			_ = json.NewEncoder(w).Encode(map[string]any{"count": 1})
		}
	}))
	defer esSrv.Close()
	es := nosql.NewElasticsearch(nosql.ElasticsearchConfig{Endpoint: esSrv.URL, APIKey: "es-key"})
	if err := es.Put(ctx, "trees", "e1", nosql.Document{"name": "Cedar"}); err != nil {
		t.Fatalf("ES Put: %v", err)
	}
	if docs, err := es.Find(ctx, "trees", nosql.Query{Filter: map[string]any{"name": "Cedar"}}); err != nil || len(docs) != 1 {
		t.Fatalf("ES Find: err=%v docs=%v", err, docs)
	}

	// 3. Google Cloud Firestore REST v1
	fsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPatch:
			_, _ = w.Write([]byte(`{}`))
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"fields": map[string]any{
					"name":  map[string]any{"stringValue": "Pine"},
					"count": map[string]any{"integerValue": "7"},
				},
			})
		case http.MethodPost:
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"document": map[string]any{
					"fields": map[string]any{"name": map[string]any{"stringValue": "Pine"}},
				},
			}})
		}
	}))
	defer fsSrv.Close()
	fs := nosql.NewFirestore(nosql.FirestoreConfig{Endpoint: fsSrv.URL, ProjectID: "proj-1", AccessToken: "tok"})
	if err := fs.Put(ctx, "trees", "f1", nosql.Document{"name": "Pine", "count": 7}); err != nil {
		t.Fatalf("Firestore Put: %v", err)
	}
	if doc, err := fs.Get(ctx, "trees", "f1"); err != nil || doc["name"] != "Pine" || doc["count"] != int64(7) {
		t.Fatalf("Firestore Get: err=%v doc=%v", err, doc)
	}

	// 4. CouchDB / Cloudant
	couchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut:
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"_id": "c1", "_rev": "1-abc", "name": "Oak"})
		case r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{{"_id": "c1", "name": "Oak"}}})
		case r.Method == http.MethodDelete:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer couchSrv.Close()
	couch := nosql.NewCouchDB(nosql.CouchDBConfig{Endpoint: couchSrv.URL, Username: "admin", Password: "pw"})
	if err := couch.Put(ctx, "trees", "c1", nosql.Document{"name": "Oak"}); err != nil {
		t.Fatalf("CouchDB Put: %v", err)
	}
	if err := couch.Delete(ctx, "trees", "c1"); err != nil {
		t.Fatalf("CouchDB Delete: %v", err)
	}

	// 5. MongoDB Data API
	mongoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/action/replaceOne"), strings.HasSuffix(r.URL.Path, "/action/deleteOne"):
			_, _ = w.Write([]byte(`{"matchedCount":1}`))
		case strings.HasSuffix(r.URL.Path, "/action/findOne"):
			_ = json.NewEncoder(w).Encode(map[string]any{"document": map[string]any{"_id": "m1", "name": "Birch"}})
		case strings.HasSuffix(r.URL.Path, "/action/find"):
			_ = json.NewEncoder(w).Encode(map[string]any{"documents": []map[string]any{{"_id": "m1", "name": "Birch"}}})
		}
	}))
	defer mongoSrv.Close()
	mongo := nosql.NewMongoDataAPI(nosql.MongoDataAPIConfig{Endpoint: mongoSrv.URL, APIKey: "m-key", DataSource: "Cluster0", Database: "app"})
	if err := mongo.Put(ctx, "trees", "m1", nosql.Document{"name": "Birch"}); err != nil {
		t.Fatalf("Mongo Put: %v", err)
	}
	if doc, err := mongo.Get(ctx, "trees", "m1"); err != nil || doc["name"] != "Birch" {
		t.Fatalf("Mongo Get: err=%v doc=%v", err, doc)
	}

	// 6. InfluxDB v2/v3 Line Protocol + Flux Query
	var writtenLP string
	influxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/api/v2/write") {
			b, _ := io.ReadAll(r.Body)
			writtenLP = string(b)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write([]byte(",result,table,_value\n,,42.5\n"))
	}))
	defer influxSrv.Close()
	influx := nosql.NewInfluxDB(nosql.InfluxDBConfig{Endpoint: influxSrv.URL, Org: "forest", Bucket: "telemetry", Token: "tok"})
	ts := time.Unix(1700000000, 0).UTC()
	if err := influx.WritePoints(ctx, nosql.Point{
		Measurement: "cpu",
		Tags:        map[string]string{"host": "web-1"},
		Fields:      map[string]any{"usage": 42.5, "cores": 8},
		Timestamp:   ts,
	}); err != nil {
		t.Fatalf("InfluxDB WritePoints: %v", err)
	}
	if !strings.Contains(writtenLP, "cpu,host=web-1 cores=8i,usage=42.5 1700000000000000000") {
		t.Fatalf("unexpected Line Protocol: %q", writtenLP)
	}
	csv, err := influx.QueryFlux(ctx, `from(bucket:"telemetry") |> range(start: -1h)`)
	if err != nil || !strings.Contains(csv, "42.5") {
		t.Fatalf("InfluxDB QueryFlux failed: err=%v csv=%q", err, csv)
	}
}

func TestStatusErrorsOmitDocumentPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	for name, store := range map[string]nosql.Store{
		"elasticsearch": nosql.NewElasticsearch(nosql.ElasticsearchConfig{Endpoint: srv.URL}),
		"couchdb":       nosql.NewCouchDB(nosql.CouchDBConfig{Endpoint: srv.URL}),
		"firestore":     nosql.NewFirestore(nosql.FirestoreConfig{Endpoint: srv.URL, ProjectID: "example"}),
	} {
		_, err := store.Get(t.Context(), "orders", "sensitive-id")
		if err == nil || err.Error() != name+": HTTP 503: unavailable" {
			t.Errorf("%s status error = %v", name, err)
		}
	}
}
