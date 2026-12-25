package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestStudioMembership(t *testing.T) {
	member := Member{Name: "Jo", Studio: "ink"}
	app := newApp(map[string]Member{"Bearer sample": member})
	defer app.Close(t.Context())

	for _, endpoint := range []string{"me", "profile"} {
		for _, tc := range []struct {
			studio, authorization string
			want                  int
		}{
			{"ink", "", 401},
			{"ink", "Bearer unknown", 401},
			{"paper", "Bearer sample", 404},
			{"ink", "Bearer sample", 200},
		} {
			path := "/studios/" + tc.studio + "/" + endpoint
			req := httptest.NewRequest("GET", path, nil)
			if tc.authorization != "" {
				req.Header.Set("Authorization", tc.authorization)
			}
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("GET %s: got %d %s, want %d", path, rec.Code, rec.Body, tc.want)
			}
			if rec.Code == 200 {
				var got Member
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got != member {
					t.Fatalf("GET %s: unexpected profile %s", path, rec.Body)
				}
			}
		}
	}
}
