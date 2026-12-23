package memory_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/memory"
)

func TestHandler(t *testing.T) {
	e := memory.New(memory.Config{Embedder: &bowEmbedder{}})
	mux := http.NewServeMux()
	mux.Handle("/api/memory/", http.StripPrefix("/api/memory", memory.Handler(e)))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	call := func(method, path, body string, wantStatus int, out any) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, srv.URL+"/api/memory"+path, rd)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != wantStatus {
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, resp.StatusCode, wantStatus, data)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
			t.Fatalf("content type %q", ct)
		}
		if out != nil {
			if err := json.Unmarshal(data, out); err != nil {
				t.Fatalf("%s %s: %v: %s", method, path, err, data)
			}
		}
	}

	var added memory.AddResult
	call("POST", "/memories", `{"text":"Prefers aisle seats","user_id":"u1","metadata":{"src":"api"}}`, 200, &added)
	if len(added.Results) != 1 || added.Results[0].Event != memory.EventAdd {
		t.Fatalf("add: %+v", added)
	}
	id := added.Results[0].ID
	call("POST", "/memories", `{"messages":[{"role":"user","content":"Flies from Berlin"}],"user_id":"u2","infer":false}`, 200, nil)

	var hits struct{ Results []map[string]any }
	call("POST", "/search", `{"query":"aisle seat","user_id":"u1"}`, 200, &hits)
	if len(hits.Results) != 1 || hits.Results[0]["id"] != id || hits.Results[0]["score"] == nil {
		t.Fatalf("search: %+v", hits)
	}
	if _, leaked := hits.Results[0]["embedding"]; leaked {
		t.Fatal("embedding must not be serialized")
	}

	var list struct{ Results []memory.Item }
	call("GET", "/memories?user_id=u1", "", 200, &list)
	if len(list.Results) != 1 || list.Results[0].Metadata["src"] != "api" {
		t.Fatalf("list: %+v", list)
	}
	call("GET", `/memories?user_id=u1&filters=%7B%22src%22%3A%22nope%22%7D`, "", 200, &list)
	if len(list.Results) != 0 {
		t.Fatalf("filtered list: %+v", list)
	}

	var it memory.Item
	call("GET", "/memories/"+id, "", 200, &it)
	if it.Text != "Prefers aisle seats" {
		t.Fatalf("get: %+v", it)
	}
	call("PUT", "/memories/"+id, `{"text":"Prefers window seats"}`, 200, &it)
	if it.Text != "Prefers window seats" || it.Version != 2 {
		t.Fatalf("update: %+v", it)
	}
	var hist struct{ Results []memory.Event }
	call("GET", "/memories/"+id+"/history", "", 200, &hist)
	if len(hist.Results) != 2 || hist.Results[1].Type != memory.EventUpdate {
		t.Fatalf("history: %+v", hist)
	}
	call("GET", "/memories?user_id=u1&include_invalid=true", "", 200, &list)
	if len(list.Results) != 2 {
		t.Fatalf("include_invalid: %+v", list)
	}

	var errBody struct{ Error string }
	call("GET", "/memories/missing", "", 404, &errBody)
	if errBody.Error == "" {
		t.Fatal("missing error message")
	}
	call("POST", "/search", `{"query":""}`, 400, &errBody)
	call("POST", "/search", `{bad json`, 400, &errBody)
	call("POST", "/memories", `{"text":"x"}`, 400, &errBody)
	if !strings.Contains(errBody.Error, "user_id") {
		t.Fatalf("scope error: %q", errBody.Error)
	}
	call("POST", "/memories", `{"text":"x","user_id":"u1","infer":true}`, 400, &errBody)
	call("DELETE", "/memories", "", 400, &errBody)
	call("GET", "/memories?limit=-1", "", 400, &errBody)
	call("GET", "/memories?as_of=yesterday", "", 400, &errBody)
	call("GET", "/nope", "", 404, &errBody)
	big := bytes.Repeat([]byte("a"), 5<<20)
	call("POST", "/memories", `{"text":"`+string(big)+`","user_id":"u1"}`, 413, &errBody)

	call("DELETE", "/memories/"+id, "", 200, nil)
	call("DELETE", "/memories/"+id, "", 404, nil)
	call("DELETE", "/memories?user_id=u2", "", 200, nil)
	call("GET", "/memories", "", 200, &list)
	if len(list.Results) != 0 {
		t.Fatalf("after deletes: %+v", list)
	}
}
