package forest_test

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/nuulabhq/goforest"
)

func ExampleForm() {
	type LoginForm struct {
		Email    string `form:"email" validate:"required,email" limit:"max_bytes=128"`
		Remember bool   `form:"remember" default:"false"`
	}

	app := forest.New(nil)
	app.Router().POST("/login", forest.Handle(func(c *forest.Ctx, form forest.Form[LoginForm]) (forest.TextResponse, error) {
		return forest.TextResponse{
			Status: http.StatusOK,
			Body:   fmt.Sprintf("welcome %s (remember=%t)", form.Value.Email, form.Value.Remember),
		}, nil
	}))

	vals := url.Values{"email": {"ada@example.com"}, "remember": {"true"}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	fmt.Println(rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	// Output: 200 text/plain; charset=utf-8 welcome ada@example.com (remember=true)
}

func ExampleMultipart() {
	type ReportUpload struct {
		Title  string                `form:"title" validate:"required,min=3" limit:"max_bytes=64"`
		Report *forest.MultipartFile `form:"report" validate:"required" limit:"max_bytes=1024,mime=text/plain,ext=.txt,sniff"`
	}

	app := forest.New(nil)
	app.Router().POST("/reports/export", forest.Handle(func(c *forest.Ctx, form forest.Multipart[ReportUpload]) (forest.DownloadAs[forest.MediaCSV], error) {
		raw, err := form.Value.Report.Bytes()
		if err != nil {
			return forest.DownloadAs[forest.MediaCSV]{}, err
		}
		csv := fmt.Sprintf("title,bytes\n%s,%d\n", form.Value.Title, len(raw))
		return forest.DownloadAs[forest.MediaCSV]{
			DownloadResponse: forest.DownloadResponse{
				Filename: "summary.csv",
				Data:     []byte(csv),
			},
		}, nil
	}))

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("title", "Cedar")
	part, _ := mw.CreateFormFile("report", "cedar.txt")
	_, _ = io.WriteString(part, "dry")
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/reports/export", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	fmt.Println(rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Content-Disposition"))
	fmt.Print(rec.Body.String())
	// Output:
	// 200 text/csv attachment; filename="summary.csv"
	// title,bytes
	// Cedar,3
}
