package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/mod/semver"
)

const Version = 1

// MinForest is the first release supporting the plugin API.
const MinForest = "v0.8.0"
const MaxBytes = 256 << 10

var (
	slug       = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	actionName = regexp.MustCompile(`^[a-z][A-Za-z0-9_]{0,47}$`)
	fieldName  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	permission = regexp.MustCompile(`^[a-z][a-z0-9_.:-]{0,95}$`)
	envName    = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
)

// Features returns a fresh list in wizard order.
func Features() []string {
	return []string{"service", "rest", "sdk", "ai", "mcp", "database", "graphql", "webhook", "command", "job", "workflow"}
}
func (m Manifest) Has(feature string) bool { return slices.Contains(m.Features, feature) }
func ToolName(id, action string) string    { return strings.ReplaceAll(id, "/", "__") + "__" + action }
func ValidID(id string) bool {
	a, b, ok := strings.Cut(id, "/")
	return ok && validSlug(a) && validSlug(b)
}
func validSlug(s string) bool {
	if !slug.MatchString(s) || strings.HasSuffix(s, "-") {
		return false
	}
	switch s {
	case "prn", "nul", "con", "aux", "internal", "vendor", "testdata":
		return false
	}
	return !(len(s) == 4 && (strings.HasPrefix(s, "com") || strings.HasPrefix(s, "lpt")) && s[3] >= '1' && s[3] <= '9')
}
func ValidVersion(s string) bool {
	return semver.IsValid(s) && semver.Canonical(s) == s && semver.Prerelease(s) == "" && len(s) <= 40
}

// Compatible checks the minimum release and excludes unreviewed major upgrades.
func (m Manifest) Compatible(v string) error {
	if !ValidVersion(m.Forest) || !ValidVersion(v) || semver.Major(v) != semver.Major(m.Forest) || semver.Compare(v, m.Forest) < 0 {
		return fmt.Errorf("%s requires Forest %s or later in the same major series, found %s", m.ID, m.Forest, v)
	}
	return nil
}

// Parse checks the wire contract without loading Go code. Reject aliases or
// duplicate properties that two consumers might otherwise interpret differently.
func Parse(data []byte) (Manifest, error) {
	var m Manifest
	if len(data) > MaxBytes || !utf8.Valid(data) {
		return m, fmt.Errorf("expected a UTF-8 manifest up to %d bytes", MaxBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := checkKeys(dec, 0, false); err != nil {
		return m, fmt.Errorf("%s: %w", Filename, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return m, fmt.Errorf("expected one plugin manifest")
	}
	dec = json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%s: %w", Filename, err)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func checkKeys(d *json.Decoder, depth int, fields bool) error {
	if depth > 10 {
		return fmt.Errorf("too many nested values")
	}
	tok, err := d.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return fmt.Errorf("null is not a plugin value")
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		var name string
		if tok == json.Delim('{') {
			t, err := d.Token()
			if err != nil {
				return err
			}
			name, _ = t.(string)
			if seen[name] || (!fields && strings.ToLower(name) != name) {
				return fmt.Errorf("duplicate or noncanonical field %q", name)
			}
			seen[name] = true
		}
		if err := checkKeys(d, depth+1, !fields && (name == "input" || name == "output")); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

func validText(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 1024 && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (m Manifest) Validate() error {
	if m.SchemaVersion != Version || !ValidID(m.ID) || !ValidVersion(m.Version) || !ValidVersion(m.Forest) || !validText(m.Description) {
		return fmt.Errorf("expected schema_version 1, id publisher/name, version and forest like v0.8.0, and a one-line description")
	}
	if !m.Has("service") || m.Has("graphql") && !m.Has("database") || m.Has("sdk") && !m.Has("rest") && !m.Has("database") {
		return fmt.Errorf("service is required, graphql needs database and sdk needs rest or database")
	}
	for i, f := range m.Features {
		if !slices.Contains(Features(), f) || slices.Contains(m.Features[:i], f) {
			return fmt.Errorf("unknown or duplicate plugin feature %q", f)
		}
	}
	for i, k := range m.Config {
		if !envName.MatchString(k) || slices.Contains(m.Config[:i], k) {
			return fmt.Errorf("invalid or duplicate configuration name %q", k)
		}
	}
	if len(m.Actions) > 128 || len(m.Config) > 128 {
		return fmt.Errorf("too many actions or environment variables")
	}
	names, paths := map[string]bool{}, map[string]bool{}
	for _, a := range m.Actions {
		if names[a.Name] || !actionName.MatchString(a.Name) || strings.Contains(a.Name, "__") || reserved(a.Name) || !validText(a.Description) {
			return fmt.Errorf("invalid or duplicate action %q or missing description", a.Name)
		}
		names[a.Name] = true
		if (a.AI && !m.Has("ai")) || (a.MCP && !m.Has("mcp")) || (a.SDK && (!m.Has("sdk") || a.REST == "")) || (a.REST != "" && !m.Has("rest")) {
			return fmt.Errorf("%s: declare every exposed feature and a REST path for SDK actions", a.Name)
		}
		if a.REST != "" {
			suffix, ok := strings.CutPrefix(a.REST, "/plugins/"+m.ID+"/")
			if !ok || !actionName.MatchString(suffix) || paths[a.REST] || suffix == "graphql" && m.Has("graphql") || suffix == "webhook" && m.Has("webhook") {
				return fmt.Errorf("%s: expected unique /plugins/%s/action path", a.Name, m.ID)
			}
			paths[a.REST] = true
		}
		if (a.MCP || a.AI) && len(ToolName(m.ID, a.Name)) > 64 {
			return fmt.Errorf("%s: qualified tool name exceeds 64 bytes", a.Name)
		}
		if a.Permission != "" && !permission.MatchString(a.Permission) || !a.ReadOnly && (a.Permission == "" || (a.MCP || a.AI) && !a.Approval) {
			return fmt.Errorf("%s: mutations require a permission and agent mutations need approval", a.Name)
		}
		for _, fields := range []map[string]Field{a.Input, a.Output} {
			if fields == nil || len(fields) > 128 {
				return fmt.Errorf("%s: input and output must be field maps of up to 128 fields", a.Name)
			}
			for k, f := range fields {
				if !fieldName.MatchString(k) || reserved(k) || f.Description != "" && !validText(f.Description) {
					return fmt.Errorf("%s: invalid field %q", a.Name, k)
				}
				switch f.Type {
				case "string", "integer", "number", "boolean":
				default:
					return fmt.Errorf("%s: unsupported type %q for %s", a.Name, f.Type, k)
				}
			}
		}
	}
	return nil
}

func reserved(k string) bool { return k == "constructor" || k == "prototype" || k == "then" }

// DatabasePrefix namespaces physical objects by plugin ID. Go, SDK and GraphQL names stay short,
// while two publishers with a "collections" table can use the same pool.
func (m Manifest) DatabasePrefix() string {
	id := m.ID
	_, name, _ := strings.Cut(id, "/")
	hash := sha256.Sum256([]byte(id))
	return fmt.Sprintf("fp_%.12s_%x_", strings.ReplaceAll(name, "-", "_"), hash[:6])
}
