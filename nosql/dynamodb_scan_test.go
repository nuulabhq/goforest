package nosql_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest/nosql"
)

type scanStep struct {
	limit int
	body  string
}

func scanStore(t *testing.T, steps ...scanStep) *nosql.DynamoDBStore {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(requests.Add(1)) - 1
		if i >= len(steps) {
			http.Error(w, "unexpected extra scan", http.StatusBadRequest)
			return
		}
		var request struct {
			TableName         string
			ExclusiveStartKey map[string]any
			Limit             *int
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if r.Header.Get("X-Amz-Target") != "DynamoDB_20120810.Scan" || request.TableName != "reports" {
			t.Errorf("scan %d: unexpected operation or table: %v, %s", i, r.Header, request.TableName)
		}
		var previous struct{ LastEvaluatedKey map[string]any }
		if i > 0 {
			if err := json.Unmarshal([]byte(steps[i-1].body), &previous); err != nil {
				t.Error(err)
				return
			}
		}
		if !reflect.DeepEqual(request.ExclusiveStartKey, previous.LastEvaluatedKey) {
			t.Errorf("scan %d: ExclusiveStartKey = %v, want %v", i, request.ExclusiveStartKey, previous.LastEvaluatedKey)
		}
		if want := steps[i].limit; want == 0 {
			if request.Limit != nil {
				t.Errorf("scan %d: unexpected Limit = %d", i, *request.Limit)
			}
		} else if request.Limit == nil || *request.Limit != want {
			t.Errorf("scan %d: expected Limit = %d", i, want)
		}
		_, _ = io.WriteString(w, steps[i].body)
	}))
	t.Cleanup(func() {
		srv.Close()
		if got := int(requests.Load()); got != len(steps) {
			t.Errorf("made %d scans, want %d", got, len(steps))
		}
	})
	return nosql.NewDynamoDB(nosql.DynamoDBConfig{Endpoint: srv.URL})
}

func TestDynamoDBFindAcrossScanPages(t *testing.T) {
	db := scanStore(t,
		scanStep{4, `{"Items":[{"id":{"S":"a"},"park":{"S":"cedar"}},{"id":{"S":"b"},"park":{"S":"pine"}}],
			"LastEvaluatedKey":{"id":{"S":"b"},"seq":{"N":"9007199254740993"}}}`},
		scanStep{3, `{"Items":[],"LastEvaluatedKey":{"id":{"B":"Yw=="}}}`},
		scanStep{3, `{"Items":[{"id":{"S":"d"}},{"id":{"S":"e"},"park":{"S":"cedar"}},{"id":{"S":"f"},"park":{"S":"cedar"}}],
			"LastEvaluatedKey":{"id":{"S":"f"}}}`},
		scanStep{1, `{"Items":[{"id":{"S":"g"},"park":{"S":"cedar"}}],"LastEvaluatedKey":{"id":{"S":"g"}}}`},
	)
	docs, err := db.Find(t.Context(), "reports", nosql.Query{
		Filter: map[string]any{"park": "cedar"}, Offset: 2, Limit: 2,
	})
	if err != nil || len(docs) != 2 || docs[0]["id"] != "f" || docs[1]["id"] != "g" {
		t.Fatalf("Find = %v, %v, want f and g", docs, err)
	}
}

func TestDynamoDBFindAndCountFullScan(t *testing.T) {
	steps := []scanStep{
		{0, `{"Items":[{"id":{"S":"a"},"park":{"S":"cedar"}},{"id":{"S":"c"},"park":{"S":"cedar"}}],"LastEvaluatedKey":{"id":{"S":"c"}}}`},
		{0, `{"Items":[{"id":{"S":"zz"},"park":{"S":"pine"}}],"LastEvaluatedKey":{"id":{"S":"zz"}}}`},
		{0, `{"Items":[{"id":{"S":"z"},"park":{"S":"cedar"}},{"id":{"S":"y"},"park":{"S":"cedar"}}],"LastEvaluatedKey":{}}`},
	}
	filter := map[string]any{"park": "cedar"}
	t.Run("sort before slicing", func(t *testing.T) {
		docs, err := scanStore(t, steps...).Find(t.Context(), "reports", nosql.Query{
			Filter: filter, SortBy: "id", SortDesc: true, Offset: 1, Limit: 1,
		})
		if err != nil || len(docs) != 1 || docs[0]["id"] != "y" {
			t.Fatalf("Find = %v, %v, want y", docs, err)
		}
	})
	t.Run("unlimited after offset", func(t *testing.T) {
		docs, err := scanStore(t, steps...).Find(t.Context(), "reports", nosql.Query{Offset: 3})
		if err != nil || len(docs) != 2 || docs[0]["id"] != "z" || docs[1]["id"] != "y" {
			t.Fatalf("Find = %v, %v, want z and y", docs, err)
		}
	})
	t.Run("filtered count", func(t *testing.T) {
		n, err := scanStore(t, steps...).Count(t.Context(), "reports", filter)
		if err != nil || n != 4 {
			t.Fatalf("Count = %d, %v, want 4", n, err)
		}
	})
	t.Run("unfiltered count", func(t *testing.T) {
		n, err := scanStore(t, steps...).Count(t.Context(), "reports", nil)
		if err != nil || n != 5 {
			t.Fatalf("Count = %d, %v, want 5", n, err)
		}
	})
}

func TestDynamoDBScanBoundsAndErrors(t *testing.T) {
	t.Run("large offset and limit", func(t *testing.T) {
		db := scanStore(t, scanStep{math.MaxInt32, `{"Items":[]}`})
		docs, err := db.Find(t.Context(), "reports", nosql.Query{Offset: math.MaxInt, Limit: math.MaxInt})
		if err != nil || len(docs) != 0 {
			t.Fatalf("Find = %v, %v, want no matches", docs, err)
		}
	})
	t.Run("cycle in compound keys", func(t *testing.T) {
		db := scanStore(t,
			scanStep{0, `{"Items":[{"id":{"S":"a"}}],"LastEvaluatedKey":{"id":{"S":"a"},"seq":{"N":"1"}}}`},
			scanStep{0, `{"Items":[],"LastEvaluatedKey":{"id":{"S":"b"}}}`},
			scanStep{0, `{"Items":[],"LastEvaluatedKey":{"seq":{"N":"1"},"id":{"S":"a"}}}`},
		)
		n, err := db.Count(t.Context(), "reports", nil)
		if n != 0 || err == nil || !strings.Contains(err.Error(), "repeated LastEvaluatedKey") {
			t.Fatalf("Count = %d, %v, want no partial count and a repeated key error", n, err)
		}
	})
	t.Run("invalid second response", func(t *testing.T) {
		db := scanStore(t,
			scanStep{0, `{"Items":[{"id":{"S":"a"}}],"LastEvaluatedKey":{"id":{"S":"a"}}}`},
			scanStep{0, `{"Items":`},
		)
		docs, err := db.Find(t.Context(), "reports", nosql.Query{})
		if err == nil || docs != nil {
			t.Fatalf("Find = %v, %v, want no partial results and a decode error", docs, err)
		}
	})
	t.Run("canceled scan", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"Items":[{"id":{"S":"a"}}],"LastEvaluatedKey":{"id":{"S":"a"}}}`)
				return
			}
			cancel()
			_, _ = io.WriteString(w, `{"Items":[],"LastEvaluatedKey":{"id":{"S":"b"}}}`)
		}))
		defer srv.Close()
		db := nosql.NewDynamoDB(nosql.DynamoDBConfig{Endpoint: srv.URL})
		n, err := db.Count(ctx, "reports", nil)
		if !errors.Is(err, context.Canceled) || n != 0 || requests.Load() != 2 {
			t.Fatalf("Count = %d, %v after %d requests, want canceled on second scan", n, err, requests.Load())
		}
	})
}
