package httpclient

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/trace"
)

const defaultErrorSnippetLimit int64 = 64 << 10 // 64 KiB

// RawResponse holds an unbuffered outbound HTTP response whose Body is owned
// by the caller. Callers MUST call Close (or Body.Close) when finished to
// release the underlying connection, per-call timeout, and trace span.
type RawResponse struct {
	Status   int
	Headers  http.Header
	Body     io.ReadCloser
	Response *http.Response
	URL      string

	closeOnce sync.Once
	closeErr  error
	closeFn   func() error
}

// Close closes the underlying HTTP response body and releases any per-call
// timeout and tracing span. Safe to call multiple times.
func (r *RawResponse) Close() error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		if r.closeFn != nil {
			r.closeErr = r.closeFn()
		}
	})
	return r.closeErr
}

// ErrOnStatus returns nil when Status is 2xx. For any non-2xx status, it reads
// up to maxBytes of Body (defaulting to 64 KiB when maxBytes <= 0), closes the
// response, and returns a *StatusError.
func (r *RawResponse) ErrOnStatus(maxBytes int64) error {
	if r == nil || (r.Status >= 200 && r.Status < 300) {
		return nil
	}
	if maxBytes <= 0 {
		maxBytes = defaultErrorSnippetLimit
	}
	snippet, _ := io.ReadAll(io.LimitReader(r.Body, maxBytes))
	_ = r.Close()
	return &StatusError{
		Status: r.Status,
		Body:   string(snippet),
		URL:    r.URL,
	}
}

type trackedReadCloser struct {
	io.Reader
	closeFn func() error
}

func (t *trackedReadCloser) Close() error {
	return t.closeFn()
}

// DoRaw executes a single unbuffered outbound HTTP request without automatically
// retrying or reading the response body into memory.
//
// Config.Timeout applies through receipt of response headers. The caller's
// context or WithTimeout governs the lifetime of the response body.
// The caller owns the returned *RawResponse and MUST call Close
// (or Body.Close) when finished, including for non-2xx status codes.
func (c *Client) DoRaw(ctx context.Context, method, path string, body io.Reader, opts ...CallOption) (*RawResponse, error) {
	return c.doRaw(ctx, method, path, body, "", collectCallOptions(opts))
}

func (c *Client) doRaw(ctx context.Context, method, path string, body io.Reader, defaultContentType string, opt callOptions) (*RawResponse, error) {
	var release context.CancelFunc
	var headerTimer *time.Timer
	if opt.timeout > 0 {
		ctx, release = context.WithTimeout(ctx, opt.timeout)
	} else {
		// A normal http.Client timeout would also interrupt the response
		// stream. Keep the request alive after dispatch by stopping our
		// own timer as soon as the final response headers arrive.
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		release = func() { cancel(context.Canceled) }
		headerTimer = time.AfterFunc(c.httpClient.Timeout, func() { cancel(context.DeadlineExceeded) })
	}

	fullURL := c.resolveURL(path, opt.query)
	ctx, sp := trace.Start(ctx, trace.KindHTTP, "http.client "+method+" "+path,
		trace.WithAttrs(map[string]any{
			"http.method": method,
			"http.url":    fullURL,
		}),
	)

	req, err := c.prepareRequest(ctx, method, fullURL, body, defaultContentType, opt)
	if err != nil {
		if headerTimer != nil {
			headerTimer.Stop()
		}
		sp.End(err)
		release()
		return nil, err
	}

	// net/http can wait for a request body read to return on cancellation.
	// Unblock the pipe even when its source is stuck inside Read.
	if upload, ok := body.(*multipartBody); ok {
		context.AfterFunc(ctx, func() { _ = upload.Close() })
	}
	httpResp, err := c.streamingHTTPClient().Do(req)
	if headerTimer != nil && !headerTimer.Stop() {
		if err == nil {
			_ = httpResp.Body.Close()
		}
		err = context.DeadlineExceeded
	}
	if err != nil {
		sp.End(err)
		release()
		return nil, err
	}

	sp.SetAttr("http.status_code", httpResp.StatusCode)

	for _, inter := range c.respInter {
		if err := inter(httpResp); err != nil {
			_ = httpResp.Body.Close()
			sp.End(err)
			release()
			return nil, err
		}
	}

	origBody := httpResp.Body
	raw := &RawResponse{
		Status:   httpResp.StatusCode,
		Headers:  httpResp.Header,
		Response: httpResp,
		URL:      fullURL,
	}
	raw.closeFn = func() error {
		err := origBody.Close()
		release()
		sp.End(err)
		return err
	}
	tracked := &trackedReadCloser{
		Reader:  origBody,
		closeFn: raw.Close,
	}
	raw.Body = tracked
	httpResp.Body = tracked
	return raw, nil
}

// Stream executes an unbuffered outbound HTTP request, checks for a 2xx status
// (returning *StatusError on non-2xx), invokes fn with the open *RawResponse,
// and guarantees the response body is closed when fn returns.
func (c *Client) Stream(ctx context.Context, method, path string, body io.Reader, fn func(*RawResponse) error, opts ...CallOption) error {
	resp, err := c.DoRaw(ctx, method, path, body, opts...)
	if err != nil {
		return err
	}
	defer resp.Close()

	if err := resp.ErrOnStatus(defaultErrorSnippetLimit); err != nil {
		return err
	}
	if fn == nil {
		return nil
	}
	return fn(resp)
}

// Download streams a GET response directly into dst without buffering the full
// body in memory. Cancelling ctx aborts the transfer and closes the response body.
func (c *Client) Download(ctx context.Context, path string, dst io.Writer, opts ...CallOption) (int64, http.Header, error) {
	var (
		written int64
		headers http.Header
	)
	err := c.Stream(ctx, http.MethodGet, path, nil, func(resp *RawResponse) error {
		headers = resp.Headers
		n, copyErr := io.Copy(dst, resp.Body)
		written = n
		if copyErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return copyErr
		}
		return nil
	}, opts...)
	return written, headers, err
}
