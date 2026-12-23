package trace

import (
	"encoding/json"
	"strings"
)

// Redacted replaces the value of an attribute whose key names a secret.
const Redacted = "[redacted]"

// secretKeys are attribute names (compared case-insensitively, after the
// last "." and with "-" read as "_") whose values are never recorded.
var secretKeys = map[string]bool{
	"api_key": true, "apikey": true, "x_api_key": true,
	"authorization": true, "proxy_authorization": true, "bearer": true,
	"password": true, "passwd": true, "passphrase": true,
	"secret": true, "client_secret": true, "secret_key": true, "private_key": true,
	"token": true, "access_token": true, "refresh_token": true, "id_token": true, "auth_token": true, "session_token": true,
	"cookie": true, "set_cookie": true,
}

// IsSecretKey reports whether an attribute named key holds a secret and is
// recorded as Redacted. It matches whole names ("api_key", "http.authorization",
// "X-Api-Key"), not substrings, so "tokens_in" is kept.
func IsSecretKey(key string) bool {
	k := strings.ToLower(key)
	if i := strings.LastIndexByte(k, '.'); i >= 0 {
		k = k[i+1:]
	}
	return secretKeys[strings.ReplaceAll(k, "-", "_")]
}

// attrValue clamps an attribute value, or redacts it when key names a secret.
func attrValue(key string, v any) any {
	if IsSecretKey(key) {
		return Redacted
	}
	return clampAttr(v)
}

// redactValue copies maps (and slices of maps) in v with secret keys
// redacted, for input and output previews. changed reports whether anything
// was redacted; other values are returned as is.
func redactValue(v any, depth int) (out any, changed bool) {
	if depth > 16 {
		return v, false
	}
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, val := range t {
			if IsSecretKey(k) {
				m[k], changed = Redacted, true
				continue
			}
			r, c := redactValue(val, depth+1)
			m[k], changed = r, changed || c
		}
		return m, changed
	case map[string]string:
		m := make(map[string]string, len(t))
		for k, val := range t {
			if IsSecretKey(k) {
				m[k], changed = Redacted, true
			} else {
				m[k] = val
			}
		}
		return m, changed
	case []any:
		l := make([]any, len(t))
		for i, val := range t {
			r, c := redactValue(val, depth+1)
			l[i], changed = r, changed || c
		}
		return l, changed
	}
	return v, false
}

// redactJSON redacts secret keys in a JSON object or array preview. Text
// that is not JSON, or has no secret keys, is returned unchanged.
func redactJSON(s string) string {
	t := strings.TrimSpace(s)
	if len(t) < 2 || len(t) > 1<<20 || (t[0] != '{' && t[0] != '[') || !mightHoldSecret(t) {
		return s
	}
	var v any
	if json.Unmarshal([]byte(t), &v) != nil {
		return s
	}
	r, changed := redactValue(v, 0)
	if !changed {
		return s
	}
	b, err := json.Marshal(r)
	if err != nil {
		return s
	}
	return string(b)
}

// secretHints is a cheap prefilter for redactJSON: JSON without any of these
// substrings (case-insensitively) cannot have a secret key.
var secretHints = []string{"key", "auth", "bearer", "passw", "passphrase", "secret", "token", "cookie"}

func mightHoldSecret(s string) bool {
	l := strings.ToLower(s)
	for _, h := range secretHints {
		if strings.Contains(l, h) {
			return true
		}
	}
	return false
}
