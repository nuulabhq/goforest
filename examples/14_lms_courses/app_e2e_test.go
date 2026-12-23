package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
)

func TestAlderLearnE2E(t *testing.T) {
	lms, err := NewAlderLearnApp(t.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:alderlearn_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		t.Fatalf("NewAlderLearnApp: %v", err)
	}
	defer lms.Close(t.Context())

	suite := e2e.Start(t, lms.App)

	// 1. Register instructor and student (with padded whitespace to verify TrimStringsPipe!)
	suite.Post("/api/auth/register").JSON(map[string]any{
		"email":    "  prof@alderlearn.edu  ",
		"name":     "  Prof. Clara Lin  ",
		"password": "InstructorPass!2026",
		"role":     "instructor",
	}).Do().ExpectCreated().
		ExpectJSONPath("$.user.email", "prof@alderlearn.edu").
		ExpectJSONPath("$.user.name", "Prof. Clara Lin")

	suite.Post("/api/auth/register").JSON(map[string]any{
		"email":    "sam@student.edu",
		"name":     "Sam Rivera",
		"password": "StudentPass!2026",
		"role":     "student",
	}).Do().ExpectCreated()

	// Create two isolated browser-like cookie jar sessions
	instructor := suite.Clone()
	student := suite.Clone()

	// 2. Instructor logs in via Passport LocalStrategy -> receives encrypted HttpOnly cookie
	loginInst := instructor.Post("/api/auth/login").JSON(map[string]any{
		"email":    "prof@alderlearn.edu",
		"password": "InstructorPass!2026",
	}).Do().ExpectOK()

	setCookie := loginInst.Headers.Get("Set-Cookie")
	if !strings.Contains(setCookie, "alderlearn_sid=") || !strings.Contains(setCookie, "HttpOnly") {
		t.Fatalf("expected encrypted HttpOnly alderlearn_sid cookie, got: %q", setCookie)
	}

	instructor.Get("/api/auth/me").Do().
		ExpectOK().
		ExpectJSONPath("$.strategy", "session").
		ExpectJSONPath("$.user.role", "instructor")

	// 3. Instructor creates course (verify TrimStringsPipe trims whitespace) + 2 lessons
	var course Course
	instructor.Post("/api/courses").JSON(map[string]any{
		"title":         "   Distributed Go Architecture   ",
		"description":   "  Build resilient backends with Forest  ",
		"passing_score": 80,
		"quiz_answers":  []string{"B", "A"},
	}).Do().ExpectCreated().DecodeJSON(&course)

	if course.Title != "Distributed Go Architecture" || course.Description != "Build resilient backends with Forest" {
		t.Fatalf("TrimStringsPipe did not trim DTO fields: title=%q desc=%q", course.Title, course.Description)
	}

	instructor.Post(fmt.Sprintf("/api/courses/%d/lessons", course.ID)).JSON(map[string]any{
		"title":     "Lesson 2: Consensus & Raft",
		"content":   "Leader election and replicated logs.",
		"order_idx": 2,
	}).Do().ExpectCreated()

	instructor.Post(fmt.Sprintf("/api/courses/%d/lessons", course.ID)).JSON(map[string]any{
		"title":     "Lesson 1: RPC & Streaming",
		"content":   "Framing, backpressure, and cancellation.",
		"order_idx": 1,
	}).Do().ExpectCreated()

	// 4. Student logs in via encrypted cookie session
	student.Post("/api/auth/login").JSON(map[string]any{
		"email":    "sam@student.edu",
		"password": "StudentPass!2026",
	}).Do().ExpectOK()

	// Verify student is BLOCKED (403) from creating a course!
	student.Post("/api/courses").JSON(map[string]any{
		"title":        "Unauthorized Course",
		"quiz_answers": []string{"A"},
	}).Do().ExpectStatus(http.StatusForbidden)

	// 5. Student enrolls (verifies nested Preload("Course.Lessons"))
	student.Post(fmt.Sprintf("/api/courses/%d/enroll", course.ID)).Do().
		ExpectCreated().
		ExpectJSONPath("$.completed", false).
		ExpectJSONLen("$.course.lessons", 2)

	// 6. Student views course with preloaded lessons ordered by order_idx
	student.Get(fmt.Sprintf("/api/courses/%d", course.ID)).Do().
		ExpectOK().
		ExpectJSONLen("$.lessons", 2).
		ExpectJSONPath("$.lessons[0].title", "Lesson 1: RPC & Streaming").
		ExpectJSONPath("$.lessons[1].title", "Lesson 2: Consensus & Raft")

	// Certificate blocked before passing quiz
	student.Get(fmt.Sprintf("/api/courses/%d/certificate", course.ID)).Do().ExpectStatus(http.StatusForbidden)

	// 7. Student submits quiz answers -> graded 100%, completed: true
	student.Post(fmt.Sprintf("/api/courses/%d/quiz", course.ID)).JSON(map[string]any{
		"answers": []string{"B", "A"},
	}).Do().ExpectCreated().
		ExpectJSONPath("$.score", 100).
		ExpectJSONPath("$.completed", true)

	// 8. Student downloads completion certificate as StreamableFile!
	student.Get(fmt.Sprintf("/api/courses/%d/certificate", course.ID)).Do().
		ExpectOK().
		ExpectHeaderContains("Content-Disposition", fmt.Sprintf(`attachment; filename="certificate-course-%d.txt"`, course.ID)).
		ExpectBodyContains("ALDERLEARN CERTIFICATE OF COMPLETION").
		ExpectBodyContains("Sam Rivera").
		ExpectBodyContains("Distributed Go Architecture").
		ExpectBodyContains("100%")
}

func BenchmarkAlderLearnCoursePreload(b *testing.B) {
	lms, err := NewAlderLearnApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:alderlearn_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		b.Fatalf("NewAlderLearnApp: %v", err)
	}
	b.Cleanup(func() { _ = lms.Close(b.Context()) })

	// Seed user + course + lessons
	regRec := httptest.NewRecorder()
	regReq := httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader(`{
		"email":"bench@alderlearn.edu","name":"Bench Instructor","password":"Password!123","role":"instructor"
	}`))
	regReq.Header.Set("Content-Type", "application/json")
	lms.App.ServeHTTP(regRec, regReq)

	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{
		"email":"bench@alderlearn.edu","password":"Password!123"
	}`))
	loginReq.Header.Set("Content-Type", "application/json")
	lms.App.ServeHTTP(loginRec, loginReq)
	cookies := loginRec.Result().Cookies()

	u, _ := lms.Users.Query().WhereEq("email", "bench@alderlearn.edu").First(b.Context())
	c := &Course{Title: "Bench Course", InstructorID: u.ID, PassingScore: 70, QuizAnswers: []string{"A"}}
	_ = lms.Courses.Create(b.Context(), c)
	_ = lms.Lessons.Create(b.Context(), &Lesson{CourseID: c.ID, Title: "L1", Content: "Body 1", OrderIdx: 1})
	_ = lms.Lessons.Create(b.Context(), &Lesson{CourseID: c.ID, Title: "L2", Content: "Body 2", OrderIdx: 2})

	path := fmt.Sprintf("/api/courses/%d", c.ID)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		for _, ck := range cookies {
			req.AddCookie(ck)
		}
		lms.App.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
}
