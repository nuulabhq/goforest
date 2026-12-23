// Package request retries rejected provider requests before any response is streamed.
package request

import (
	"net/http"
	"strconv"
	"time"

	"github.com/nuulabhq/goforest/core"
)

func retryAfter(r *http.Response) time.Duration {
	s := r.Header.Get("Retry-After")
	if seconds, err := strconv.ParseUint(s, 10, 32); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if t, err := http.ParseTime(s); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

func Do(c *http.Client, r *http.Request, decode func(*http.Response) error) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := c.Do(r)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 400 {
			return resp, nil
		}
		e := &core.ProviderError{Status: resp.StatusCode, RetryAfter: retryAfter(resp), Cause: decode(resp)}
		resp.Body.Close()
		if !e.Temporary() || attempt >= 2 || e.RetryAfter > 30*time.Second || r.GetBody == nil {
			return nil, e
		}
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After(max(e.RetryAfter, (150*time.Millisecond)<<attempt)):
		}
		r = r.Clone(r.Context())
		r.Body, err = r.GetBody()
		if err != nil {
			return nil, err
		}
	}
}
