package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
)

func jsonStr(t *testing.T, resp *e2e.Response, path string) string {
	t.Helper()
	var root any
	resp.DecodeJSON(&root)
	v, ok := e2e.EvalJSONPath(root, path)
	if !ok || v == nil {
		t.Fatalf("JSONPath %q not found in %s", path, string(resp.Body))
	}
	if f, ok := v.(float64); ok {
		return fmt.Sprintf("%.0f", f)
	}
	return fmt.Sprint(v)
}

func TestPineCRME2E(t *testing.T) {
	crm, err := NewPineCRMApp(t.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:crm_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		t.Fatalf("NewPineCRMApp: %v", err)
	}
	defer crm.Close(t.Context())

	suite := e2e.Start(t, crm.App)

	mint := func(email, role string) *e2e.Suite {
		res := suite.Post("/api/v1/auth/token").JSON(map[string]any{
			"email": email,
			"role":  role,
		}).Do().ExpectCreated()
		return suite.AsBearer(jsonStr(t, res, "$.access_token"))
	}

	repAlice := mint("alice@pinecrm.io", "rep")
	repBob := mint("bob@pinecrm.io", "rep")
	manager := mint("vp@pinecrm.io", "manager")

	// 1. Create companies & contacts
	c1Res := repAlice.Post("/api/v1/companies").JSON(map[string]any{
		"name":     "Redwood Robotics",
		"industry": "Robotics",
		"domain":   "redwood.ai",
	}).Do().ExpectCreated()
	comp1ID := jsonStr(t, c1Res, "$.id")

	c2Res := repAlice.Post("/api/v1/companies").JSON(map[string]any{
		"name":     "Summit Cloud",
		"industry": "Infrastructure",
		"domain":   "summitcloud.dev",
	}).Do().ExpectCreated()
	comp2ID := jsonStr(t, c2Res, "$.id")

	var id1, id2 int64
	_, _ = fmt.Sscanf(comp1ID, "%d", &id1)
	_, _ = fmt.Sscanf(comp2ID, "%d", &id2)

	repAlice.Post("/api/v1/contacts").JSON(map[string]any{
		"company_id": id1,
		"name":       "Elena CTO",
		"email":      "elena@redwood.ai",
		"title":      "CTO",
	}).Do().ExpectCreated().ExpectJSONPath("$.company.name", "Redwood Robotics")

	// 2. Create 4 deals across reps and amounts
	d1Res := repAlice.Post("/api/v1/deals").JSON(map[string]any{
		"company_id":   id1,
		"title":        "Enterprise Cloud Platform",
		"stage":        "proposal",
		"amount_cents": 2500000,
	}).Do().ExpectCreated()
	deal1ID := jsonStr(t, d1Res, "$.id")

	repAlice.Post("/api/v1/deals").JSON(map[string]any{
		"company_id":   id2,
		"title":        "Cloud Starter Pack",
		"stage":        "qualified",
		"amount_cents": 500000,
	}).Do().ExpectCreated()

	repBob.Post("/api/v1/deals").JSON(map[string]any{
		"company_id":   id1,
		"title":        "Robotics Cloud Expansion",
		"stage":        "lead",
		"amount_cents": 1500000,
	}).Do().ExpectCreated()

	repBob.Post("/api/v1/deals").JSON(map[string]any{
		"company_id":   id2,
		"title":        "Annual Support Renewal",
		"stage":        "won",
		"amount_cents": 800000,
	}).Do().ExpectCreated()

	// 3. Drizzle Col[T] filtering: And + Between (1,000,000..3,000,000) + ILike ("%cloud%") + Paginate
	filtered := repAlice.Get("/api/v1/deals?min_amount=1000000&max_amount=3000000&q=CLOUD&page=1&per_page=10").Do().ExpectOK()
	filtered.ExpectJSONPath("$.total", float64(2))
	filtered.ExpectBodyContains("Enterprise Cloud Platform")
	filtered.ExpectBodyContains("Robotics Cloud Expansion")
	if strings.Contains(string(filtered.Body), "Cloud Starter Pack") {
		t.Fatalf("Between filter should have excluded 500000 deal: %s", string(filtered.Body))
	}

	// 4. Cursor pagination (2 pages of size 2)
	cp1 := repAlice.Get("/api/v1/deals/cursor?limit=2").Do().ExpectOK()
	cp1.ExpectJSONPath("$.has_more", true)
	nextCur := jsonStr(t, cp1, "$.next_cursor")

	cp2 := repAlice.Get("/api/v1/deals/cursor?limit=2&after=" + nextCur).Do().ExpectOK()
	cp2.ExpectJSONPath("$.has_more", false)
	cp2.ExpectBodyContains("Annual Support Renewal")

	// 5. CASL Ability + PolicyGuard:
	// - Alice (owner rep) can update deal1 -> 200
	repAlice.Patch("/api/v1/deals/" + deal1ID).JSON(map[string]any{
		"stage": "won",
	}).Do().ExpectOK().ExpectJSONPath("$.stage", "won")

	// - Bob (other rep) blocked -> 403 Forbidden
	repBob.Patch("/api/v1/deals/" + deal1ID).JSON(map[string]any{
		"stage": "lost",
	}).Do().ExpectStatus(403)

	// - Manager can update anyone's deal -> 200
	manager.Patch("/api/v1/deals/" + deal1ID).JSON(map[string]any{
		"amount_cents": 2750000,
	}).Do().ExpectOK().ExpectJSONPath("$.amount_cents", float64(2750000))

	// 6. GraphQL Mutation + Query + UseDataLoader (companyName)
	repAlice.GraphQL(fmt.Sprintf(
		`mutation { createDeal(companyId: %d, title: "GraphQL Strategic Deal", stage: "qualified", amountCents: 1800000) { id title stage } }`,
		id2,
	)).Do().ExpectNoErrors()

	beforeBatches := crm.DataLoaderBatchN.Load()
	gqlQ := repAlice.GraphQL(`query { deals { id title amountCents companyName } }`).Do().ExpectNoErrors()
	body := string(gqlQ.HTTP.Body)
	if !strings.Contains(body, "Redwood Robotics") || !strings.Contains(body, "Summit Cloud") || !strings.Contains(body, "GraphQL Strategic Deal") {
		t.Fatalf("unexpected GraphQL DataLoader response: %s", body)
	}
	// Verify DataLoader deduplicated repeated company_id lookups across 5 deals (2 unique companies -> <=2 queries instead of 5)
	if gotBatches := crm.DataLoaderBatchN.Load() - beforeBatches; gotBatches == 0 || gotBatches > 2 {
		t.Fatalf("expected DataLoader to deduplicate 5 deals into <=2 company queries, got %d", gotBatches)
	}

	// 7. CSV StreamableFile export
	csvRes := repAlice.Get("/api/v1/deals/export.csv").Do().
		ExpectOK().
		ExpectHeaderContains("Content-Type", "text/csv").
		ExpectHeaderContains("Content-Disposition", "deals.csv").
		ExpectBodyContains("id,title,stage,amount_cents,owner_email,company").
		ExpectBodyContains("Enterprise Cloud Platform").
		ExpectBodyContains("Redwood Robotics")
	if len(strings.Split(strings.TrimSpace(string(csvRes.Body)), "\n")) < 6 {
		t.Fatalf("expected header + 5 deal rows in CSV, got:\n%s", string(csvRes.Body))
	}
}

func BenchmarkPineCRMGraphQLDataLoader(b *testing.B) {
	crm, err := NewPineCRMApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:crm_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		b.Fatalf("NewPineCRMApp: %v", err)
	}
	b.Cleanup(func() { _ = crm.Close(b.Context()) })

	tokRec := httptest.NewRecorder()
	tokReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/token", strings.NewReader(`{"email":"bench@pinecrm.io","role":"manager"}`))
	tokReq.Header.Set("Content-Type", "application/json")
	crm.App.ServeHTTP(tokRec, tokReq)
	var tokOut map[string]any
	_ = json.Unmarshal(tokRec.Body.Bytes(), &tokOut)
	bearer := "Bearer " + tokOut["access_token"].(string)

	compRec := httptest.NewRecorder()
	compReq := httptest.NewRequest(http.MethodPost, "/api/v1/companies", strings.NewReader(`{"name":"BenchCo","industry":"SaaS","domain":"bench.co"}`))
	compReq.Header.Set("Content-Type", "application/json")
	compReq.Header.Set("Authorization", bearer)
	crm.App.ServeHTTP(compRec, compReq)
	var compOut map[string]any
	_ = json.Unmarshal(compRec.Body.Bytes(), &compOut)
	compID := int64(compOut["id"].(float64))

	for i := 0; i < 10; i++ {
		rec := httptest.NewRecorder()
		body := fmt.Sprintf(`{"company_id":%d,"title":"Bench Deal %d","stage":"proposal","amount_cents":100000}`, compID, i)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/deals", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", bearer)
		crm.App.ServeHTTP(rec, req)
	}

	gqlPayload := `{"query":"query { deals { id title amountCents companyName } }"}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(gqlPayload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", bearer)
		crm.App.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
}
