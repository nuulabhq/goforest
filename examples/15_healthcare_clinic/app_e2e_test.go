package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/orm"
)

func TestWillowCareE2E(t *testing.T) {
	wc, err := NewWillowCareApp(t.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:willowcare_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		LabUser:   "quest_lab",
		LabPass:   "LabPass!2026",
	})
	if err != nil {
		t.Fatalf("NewWillowCareApp: %v", err)
	}
	defer wc.Close(t.Context())

	// 1. Export Data Contract JSON -> verify rls_enabled: true -> ParseContractJSON -> VerifyContract
	contractPath := filepath.Join(t.TempDir(), "willowcare.contract.json")
	exported, err := wc.Engine.ExportContractJSON(contractPath, wc.Models...)
	if err != nil {
		t.Fatalf("ExportContractJSON: %v", err)
	}
	rawContract, err := os.ReadFile(contractPath)
	if err != nil {
		t.Fatalf("read contract JSON: %v", err)
	}
	if !strings.Contains(string(rawContract), `"rls_enabled": true`) {
		t.Fatalf("expected contract JSON to contain rls_enabled: true, got:\n%s", string(rawContract))
	}
	if !strings.Contains(string(rawContract), "patients_clinic_isolation") {
		t.Fatalf("expected contract JSON to contain RLS policy name, got:\n%s", string(rawContract))
	}

	parsed, err := orm.ParseContractJSON(rawContract)
	if err != nil {
		t.Fatalf("ParseContractJSON: %v", err)
	}
	if parsed.Hash != exported.Hash || !parsed.Tables["patients"].RLSEnabled || len(parsed.Tables["patients"].RLSPolicies) != 1 {
		t.Fatalf("parsed contract mismatch: %+v", parsed.Tables["patients"])
	}

	verifyReport, err := wc.Engine.VerifyContract(t.Context(), parsed)
	if err != nil || !verifyReport.Valid || verifyReport.Err() != nil {
		t.Fatalf("VerifyContract failed: report=%+v err=%v", verifyReport, err)
	}

	// Also confirm PostgreSQL RLS DDL generation emits ENABLE ROW LEVEL SECURITY & CREATE POLICY
	rlsDDL := orm.GenerateRLSDDL(orm.PostgresDialect{}, "patients", Patient{}.RLSPolicies())
	if len(rlsDDL) < 2 || !strings.Contains(rlsDDL[0], "ENABLE ROW LEVEL SECURITY") {
		t.Fatalf("unexpected PostgreSQL RLS DDL: %v", rlsDDL)
	}

	suite := e2e.Start(t, wc.App)

	// 2. Mint clinician JWTs for Clinic 101 and Clinic 202
	clinic101 := suite.AsJWT(wc.JWTSvc, auth.Claims{
		Subject: "dr.garcia@clinic101.org",
		Roles:   []string{"clinician"},
		Meta:    map[string]any{"clinic_id": 101},
	})
	clinic202 := suite.AsJWT(wc.JWTSvc, auth.Claims{
		Subject: "dr.patel@clinic202.org",
		Roles:   []string{"clinician"},
		Meta:    map[string]any{"clinic_id": 202},
	})

	// 3. Create encrypted patient record via JWT clinician
	sensitiveNote := "Patient allergic to penicillin; scheduled for blood panel."
	var createdPat struct {
		ID       int64  `json:"id"`
		ClinicID int64  `json:"clinic_id"`
		Name     string `json:"name"`
		Notes    string `json:"notes"`
	}
	clinic101.Post("/api/patients").JSON(map[string]any{
		"name":  "Maria Delgado",
		"notes": sensitiveNote,
	}).Do().ExpectCreated().DecodeJSON(&createdPat)

	if createdPat.Notes != sensitiveNote {
		t.Fatalf("expected plaintext notes returned to authorized clinician, got %q", createdPat.Notes)
	}

	// Verify raw SQLite row stores encrypted ciphertext (NOT plaintext!)
	var storedCiphertext string
	if err := wc.SQLDB.QueryRowContext(t.Context(), "SELECT encrypted_notes FROM patients WHERE id = ?", createdPat.ID).Scan(&storedCiphertext); err != nil {
		t.Fatalf("query raw encrypted_notes: %v", err)
	}
	if strings.Contains(storedCiphertext, "penicillin") || strings.Contains(storedCiphertext, "blood panel") {
		t.Fatalf("PHI notes were NOT encrypted at rest: %q", storedCiphertext)
	}

	// Authorized clinician in Clinic 101 can read decrypted patient notes
	clinic101.Get(fmt.Sprintf("/api/patients/%d", createdPat.ID)).Do().
		ExpectOK().
		ExpectJSONPath("$.notes", sensitiveNote)

	// Clinician in Clinic 202 cannot access Clinic 101's patient!
	clinic202.Get(fmt.Sprintf("/api/patients/%d", createdPat.ID)).Do().ExpectStatus(http.StatusNotFound)

	// 4. Schedule appointment and verify bilingual EN & ES notices
	var appt Appointment
	clinic101.Post("/api/appointments").JSON(map[string]any{
		"patient_id": createdPat.ID,
		"reason":     "cardiology checkup",
		"status":     "confirmed",
	}).Do().ExpectCreated().DecodeJSON(&appt)

	clinic101.Get(fmt.Sprintf("/api/appointments/%d/notice", appt.ID)).
		Header("Accept-Language", "en-US").
		Do().
		ExpectOK().
		ExpectJSONPath("$.locale", "en").
		ExpectJSONPath("$.notice", "Hello Maria Delgado, your appointment for cardiology checkup is confirmed.")

	clinic101.Get(fmt.Sprintf("/api/appointments/%d/notice", appt.ID)).
		Header("Accept-Language", "es-MX, en;q=0.5").
		Do().
		ExpectOK().
		ExpectJSONPath("$.locale", "es").
		ExpectJSONPath("$.notice", "Hola Maria Delgado, su cita para cardiology checkup está confirmed.")

	// 5. Access legacy lab endpoint via BasicAuthGuard
	suite.Get(fmt.Sprintf("/api/lab/patients/%d/summary", createdPat.ID)).Do().
		ExpectStatus(http.StatusUnauthorized).
		ExpectHeaderContains("WWW-Authenticate", "Basic")

	badBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte("quest_lab:wrong"))
	suite.Get(fmt.Sprintf("/api/lab/patients/%d/summary", createdPat.ID)).
		Header("Authorization", badBasic).
		Do().
		ExpectStatus(http.StatusUnauthorized)

	goodBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte("quest_lab:LabPass!2026"))
	suite.Get(fmt.Sprintf("/api/lab/patients/%d/summary", createdPat.ID)).
		Header("Authorization", goodBasic).
		Do().
		ExpectOK().
		ExpectJSONPath("$.lab_client", "quest_lab").
		ExpectJSONPath("$.patient_name", "Maria Delgado").
		ExpectJSONPath("$.appointment_count", 1)

	// 6. Verify strict LintMiddleware blocks unsafe SQL queries!
	// 6a. Unbounded SELECT (missing LIMIT)
	if _, err := wc.Patients.FindAll(t.Context()); !errors.Is(err, orm.ErrLintViolation) {
		t.Fatalf("expected strict LintMiddleware to block unbounded FindAll, got: %v", err)
	}
	// 6b. SELECT *
	if _, err := wc.Patients.Raw(t.Context(), "SELECT * FROM patients LIMIT 10"); !errors.Is(err, orm.ErrLintViolation) {
		t.Fatalf("expected strict LintMiddleware to block SELECT *, got: %v", err)
	}
	// 6c. Unscoped DELETE without WHERE
	if _, err := wc.Engine.Exec(t.Context(), "DELETE FROM patients"); !errors.Is(err, orm.ErrLintViolation) {
		t.Fatalf("expected strict LintMiddleware to block unscoped DELETE, got: %v", err)
	}
}

func BenchmarkWillowCarePatientEncryptRead(b *testing.B) {
	wc, err := NewWillowCareApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:willowcare_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		b.Fatalf("NewWillowCareApp: %v", err)
	}
	b.Cleanup(func() { _ = wc.Close(b.Context()) })

	tok, _ := wc.JWTSvc.Sign(auth.Claims{
		Subject: "dr.bench@clinic.org",
		Roles:   []string{"clinician"},
		Meta:    map[string]any{"clinic_id": 101},
	})
	encNotes, _ := wc.NotesCipher.EncryptString("Annual physical results normal.", []byte("clinic:101"))
	pat := &Patient{ClinicID: 101, Name: "Bench Patient", EncryptedNotes: encNotes}
	_ = wc.Patients.Create(b.Context(), pat)

	path := fmt.Sprintf("/api/patients/%d", pat.ID)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		wc.App.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
}
