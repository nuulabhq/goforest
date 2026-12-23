package main

import (
	"crypto/rand"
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

func TestOakLedgerE2E(t *testing.T) {
	ol, err := NewOakLedgerApp(t.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:ol_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		t.Fatalf("NewOakLedgerApp: %v", err)
	}
	defer ol.Close(t.Context())

	suite := e2e.Start(t, ol.App)

	// 1. Unauthenticated requests rejected
	suite.Get("/api/v1/ledger/statement").Do().ExpectStatus(401)

	// Mint Ed25519 EdDSA JWT
	tokRes := suite.Post("/api/v1/auth/token").JSON(map[string]any{
		"subject": "treasury@oakledger.io",
		"roles":   []string{"treasury", "compliance"},
	}).Do().ExpectCreated().ExpectJSONPath("$.alg", "EdDSA")
	token := jsonStr(t, tokRes, "$.access_token")
	client := suite.AsBearer(token)

	// 2. Create 2 accounts with encrypted Tax IDs
	accARes := client.Post("/api/v1/accounts").JSON(map[string]any{
		"account_number":        "OAK-1001",
		"owner_name":            "Acme Treasury",
		"currency":              "USD",
		"initial_balance_cents": 100000,
		"tax_id":                "EIN-12-3456789",
	}).Do().ExpectCreated().ExpectJSONPath("$.balance_cents", float64(100000))
	accAID := jsonStr(t, accARes, "$.id")

	accBRes := client.Post("/api/v1/accounts").JSON(map[string]any{
		"account_number":        "OAK-2002",
		"owner_name":            "Globex Settlement",
		"currency":              "USD",
		"initial_balance_cents": 25000,
		"tax_id":                "EIN-98-7654321",
	}).Do().ExpectCreated().ExpectJSONPath("$.balance_cents", float64(25000))
	accBID := jsonStr(t, accBRes, "$.id")

	// Confirm Tax ID is encrypted at rest in SQLite (not plaintext!)
	var rawEncTax string
	if err := ol.SQLDB.QueryRowContext(t.Context(), `SELECT encrypted_tax_id FROM accounts WHERE account_number = 'OAK-1001'`).Scan(&rawEncTax); err != nil {
		t.Fatalf("query raw encrypted_tax_id: %v", err)
	}
	if strings.Contains(rawEncTax, "12-3456789") || rawEncTax == "" {
		t.Fatalf("expected AES-256-GCM ciphertext in DB, got %q", rawEncTax)
	}

	// 3. Atomic double-entry transfer
	var idA, idB int64
	_, _ = fmt.Sscanf(accAID, "%d", &idA)
	_, _ = fmt.Sscanf(accBID, "%d", &idB)

	txRes := client.Post("/api/v1/transfers").JSON(map[string]any{
		"debit_account_id":  idA,
		"credit_account_id": idB,
		"amount_cents":      40000,
		"memo":              "Q1 wire settlement",
		"idempotency_key":   "idem-wire-001",
	}).Do().ExpectCreated()
	txRes.ExpectJSONPath("$.idempotent", false)
	txRes.ExpectJSONPath("$.debit_balance_cents", float64(60000))
	txRes.ExpectJSONPath("$.credit_balance_cents", float64(65000))

	// Verify optimistic locking versions incremented
	client.Get("/api/v1/accounts/" + accAID).Do().
		ExpectOK().
		ExpectJSONPath("$.balance_cents", float64(60000)).
		ExpectJSONPath("$.version", float64(2))

	// 4. Idempotent retry must NOT double-charge
	retryRes := client.Post("/api/v1/transfers").JSON(map[string]any{
		"debit_account_id":  idA,
		"credit_account_id": idB,
		"amount_cents":      40000,
		"memo":              "Q1 wire settlement",
		"idempotency_key":   "idem-wire-001",
	}).Do().ExpectOK()
	retryRes.ExpectJSONPath("$.idempotent", true)

	client.Get("/api/v1/accounts/" + accAID).Do().ExpectOK().ExpectJSONPath("$.balance_cents", float64(60000))
	client.Get("/api/v1/accounts/" + accBID).Do().ExpectOK().ExpectJSONPath("$.balance_cents", float64(65000))

	// 5. Insufficient funds rejected with 422
	client.Post("/api/v1/transfers").JSON(map[string]any{
		"debit_account_id":  idA,
		"credit_account_id": idB,
		"amount_cents":      999999,
		"memo":              "Overdraft attempt",
		"idempotency_key":   "idem-overdraft-002",
	}).Do().ExpectStatus(422)

	// Second valid transfer for multi-line NDJSON statement
	client.Post("/api/v1/transfers").JSON(map[string]any{
		"debit_account_id":  idB,
		"credit_account_id": idA,
		"amount_cents":      5000,
		"memo":              "Rebate adjustment",
		"idempotency_key":   "idem-rebate-003",
	}).Do().ExpectCreated()

	// 6. Stream NDJSON ledger statement
	stmtRes := client.Get("/api/v1/ledger/statement?account_id=" + accAID).Do().
		ExpectOK().
		ExpectHeaderContains("Content-Type", "application/x-ndjson").
		ExpectBodyContains("Q1 wire settlement").
		ExpectBodyContains("Rebate adjustment")

	lines := strings.Split(strings.TrimSpace(string(stmtRes.Body)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 NDJSON lines in statement, got %d: %s", len(lines), string(stmtRes.Body))
	}

	// 7. Rotate AES-256-GCM Cipher key and verify PII decryption still works for old + new accounts!
	newKey := make([]byte, 32)
	_, _ = rand.Read(newKey)
	if err := ol.Vault.Rotate(newKey); err != nil {
		t.Fatalf("Vault.Rotate: %v", err)
	}

	// Decrypt legacy account (encrypted with old key -> decrypted via fallback key!)
	client.Get("/api/v1/accounts/" + accAID + "/pii").Do().
		ExpectOK().
		ExpectJSONPath("$.tax_id", "EIN-12-3456789")

	// Create new account encrypted with rotated primary key and verify decryption
	accCRes := client.Post("/api/v1/accounts").JSON(map[string]any{
		"account_number":        "OAK-3003",
		"owner_name":            "Initech Vault",
		"currency":              "USD",
		"initial_balance_cents": 50000,
		"tax_id":                "EIN-55-0001122",
	}).Do().ExpectCreated()
	accCID := jsonStr(t, accCRes, "$.id")

	client.Get("/api/v1/accounts/" + accCID + "/pii").Do().
		ExpectOK().
		ExpectJSONPath("$.tax_id", "EIN-55-0001122")
}

func BenchmarkOakLedgerTransfer(b *testing.B) {
	ol, err := NewOakLedgerApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:ol_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		b.Fatalf("NewOakLedgerApp: %v", err)
	}
	b.Cleanup(func() { _ = ol.Close(b.Context()) })

	// Mint token via endpoint to keep benchmark clean
	tokRec := httptest.NewRecorder()
	tokReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/token", strings.NewReader(`{"subject":"bench@oakledger.io","roles":["treasury"]}`))
	tokReq.Header.Set("Content-Type", "application/json")
	ol.App.ServeHTTP(tokRec, tokReq)
	var tokOut map[string]any
	_ = json.Unmarshal(tokRec.Body.Bytes(), &tokOut)
	bearer := "Bearer " + tokOut["access_token"].(string)

	createAcct := func(num string, bal int64) int64 {
		rec := httptest.NewRecorder()
		body := fmt.Sprintf(`{"account_number":%q,"owner_name":"Bench","initial_balance_cents":%d,"tax_id":"EIN-00-0000"}`, num, bal)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/accounts", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", bearer)
		ol.App.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return int64(out["id"].(float64))
	}
	a1 := createAcct("BNCH-0001", 10_000_000_000)
	a2 := createAcct("BNCH-0002", 10_000_000_000)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		body := fmt.Sprintf(`{"debit_account_id":%d,"credit_account_id":%d,"amount_cents":100,"memo":"bench","idempotency_key":"bench-idem-%d"}`, a1, a2, i)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/transfers", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", bearer)
		ol.App.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			b.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
}
