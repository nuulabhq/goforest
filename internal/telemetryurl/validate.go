// Package telemetryurl validates destinations for authenticated telemetry.
package telemetryurl

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// Base accepts an HTTPS origin with an optional path prefix, or local HTTP.
// Reject userinfo and query strings so credentials never become part of a URL.
func Base(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || strings.Contains(raw, "#") {
		return "", errors.New("use a telemetry base URL without credentials, query or fragment")
	}
	loopback := strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return "", errors.New("use HTTPS for remote telemetry or HTTP on loopback")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// Token accepts only visible ASCII bytes.
func Token(value string) bool {
	return value != "" && strings.IndexFunc(value, func(r rune) bool { return r < '!' || r > '~' }) < 0
}
