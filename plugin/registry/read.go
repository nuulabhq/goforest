package registry

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"code.dny.dev/ssrf"
)

// Recheck the actual dial target after DNS resolution. Do not forward
// credentials, use environment proxies or follow redirects to another host.
var registryClient = &http.Client{
	Transport: &http.Transport{
		DialContext:            (&net.Dialer{Timeout: 8 * time.Second, Control: ssrf.New(ssrf.WithPorts(443)).Safe}).DialContext,
		IdleConnTimeout:        30 * time.Second,
		MaxResponseHeaderBytes: 32 << 10,
	},
	Timeout:       20 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func localDir(source string) bool {
	return source != "" && !strings.HasPrefix(source, "//") && !strings.HasPrefix(source, `\\`) &&
		!strings.Contains(strings.TrimPrefix(source, filepath.VolumeName(source)), ":")
}

func read(ctx context.Context, source, name string, max int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if localDir(source) {
		root, err := openDir(source)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		return readLocal(root, name, max)
	}
	base, err := url.Parse(source)
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil ||
		(base.Port() != "" && base.Port() != "443") || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, errors.New("expected a local registry directory or public HTTPS base URL without credentials or query")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.JoinPath(name).String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := registryClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("plugin registry HTTP status %d", res.StatusCode)
	}
	if res.ContentLength > max {
		return nil, errors.New("registry response exceeds size limit")
	}
	return limited(res.Body, max)
}
