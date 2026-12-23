// Package i18n provides localization & pluralization (Laravel Localization equivalent)
// with JSON/YAML locale bundles, Accept-Language/query/cookie middleware, fallback locales,
// and placeholder interpolation.
package i18n

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"

	"github.com/nuulabhq/goforest"
)

const localeCtxKey = "forest.i18n.locale"

// Bundle stores translation dictionaries keyed by locale (e.g. "en", "es", "fr")
// and dot-notated message keys (e.g. "auth.welcome").
type Bundle struct {
	mu       sync.RWMutex
	fallback string
	messages map[string]map[string]string
}

// NewBundle creates a localization Bundle with the given fallback locale (default "en").
func NewBundle(fallback ...string) *Bundle {
	fb := "en"
	if len(fallback) > 0 && fallback[0] != "" {
		fb = normalizeLocale(fallback[0])
	}
	return &Bundle{
		fallback: fb,
		messages: make(map[string]map[string]string),
	}
}

// AddLocale registers flat or nested key/value messages for a locale (e.g. "en", "en-US").
func (b *Bundle) AddLocale(locale string, msgs map[string]any) *Bundle {
	loc := normalizeLocale(locale)
	flat := make(map[string]string)
	flattenMap("", msgs, flat)
	b.mu.Lock()
	if b.messages[loc] == nil {
		b.messages[loc] = make(map[string]string, len(flat))
	}
	for k, v := range flat {
		b.messages[loc][k] = v
	}
	b.mu.Unlock()
	return b
}

// LoadFS loads all *.json, *.yaml, and *.yml locale files from fsys (filename stem = locale, e.g. en.json).
func (b *Bundle) LoadFS(fsys fs.FS) error {
	return fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := strings.ToLower(filepath.Ext(p))
		if ext != ".json" && ext != ".yaml" && ext != ".yml" {
			return nil
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		var data map[string]any
		if ext == ".json" {
			if err := json.Unmarshal(raw, &data); err != nil {
				return fmt.Errorf("i18n: parse %s: %w", p, err)
			}
		} else {
			if err := yaml.Unmarshal(raw, &data); err != nil {
				return fmt.Errorf("i18n: parse %s: %w", p, err)
			}
		}
		locale := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		b.AddLocale(locale, data)
		return nil
	})
}

// T translates key for locale, falling back to base language ("en-US" -> "en")
// and then Bundle fallback locale, interpolating `{name}` or `:name` placeholders.
func (b *Bundle) T(locale, key string, vars ...map[string]any) string {
	tmpl, ok := b.lookup(locale, key)
	if !ok {
		return key
	}
	if len(vars) > 0 && vars[0] != nil {
		return interpolate(tmpl, vars[0])
	}
	return tmpl
}

// TN translates a pluralized key using Laravel-style pipe syntax (`"1 item|:count items"` or
// `"no items|1 item|:count items"`) or `.one`/`.other`/`.zero` sub-keys.
func (b *Bundle) TN(locale, key string, count int, vars ...map[string]any) string {
	merged := map[string]any{"count": count}
	if len(vars) > 0 && vars[0] != nil {
		for k, v := range vars[0] {
			merged[k] = v
		}
	}
	// Check explicit .zero / .one / .other sub-keys first
	subKey := key + ".other"
	if count == 0 {
		if _, ok := b.lookup(locale, key+".zero"); ok {
			subKey = key + ".zero"
		}
	} else if count == 1 {
		if _, ok := b.lookup(locale, key+".one"); ok {
			subKey = key + ".one"
		}
	}
	if tmpl, ok := b.lookup(locale, subKey); ok {
		return interpolate(tmpl, merged)
	}

	tmpl, ok := b.lookup(locale, key)
	if !ok {
		return key
	}
	parts := strings.Split(tmpl, "|")
	chosen := tmpl
	switch len(parts) {
	case 2:
		if count == 1 {
			chosen = parts[0]
		} else {
			chosen = parts[1]
		}
	case 3:
		if count == 0 {
			chosen = parts[0]
		} else if count == 1 {
			chosen = parts[1]
		} else {
			chosen = parts[2]
		}
	}
	return interpolate(strings.TrimSpace(chosen), merged)
}

func (b *Bundle) lookup(locale, key string) (string, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	loc := normalizeLocale(locale)
	candidates := []string{loc}
	if base, _, ok := strings.Cut(loc, "-"); ok && base != "" {
		candidates = append(candidates, base)
	}
	if b.fallback != "" {
		candidates = append(candidates, b.fallback)
	}
	for _, cand := range candidates {
		if dict, ok := b.messages[cand]; ok {
			if val, exists := dict[key]; exists {
				return val, true
			}
		}
	}
	return "", false
}

// Middleware detects the request locale from (1) `?lang=` query param, (2) `locale` cookie,
// (3) `Accept-Language` header (with q-value sorting), or fallback locale, and stores it in ctx.
func (b *Bundle) Middleware() forest.Middleware {
	return func(next forest.HandlerFunc) forest.HandlerFunc {
		return func(ctx *forest.Ctx) error {
			loc := strings.TrimSpace(ctx.Query("lang"))
			if loc == "" {
				if ck, err := ctx.Cookie("locale"); err == nil && ck.Value != "" {
					loc = strings.TrimSpace(ck.Value)
				}
			}
			if loc == "" {
				loc = b.negotiateAcceptLanguage(ctx.Header("Accept-Language"))
			}
			if loc == "" {
				loc = b.fallback
			}
			ctx.Set(localeCtxKey, normalizeLocale(loc))
			return next(ctx)
		}
	}
}

func (b *Bundle) negotiateAcceptLanguage(header string) string {
	if header == "" {
		return b.fallback
	}
	type langPref struct {
		tag string
		q   float64
	}
	var prefs []langPref
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		tag, rest, _ := strings.Cut(part, ";")
		tag = normalizeLocale(tag)
		q := 1.0
		for _, p := range strings.Split(rest, ";") {
			p = strings.TrimSpace(p)
			if strings.HasPrefix(p, "q=") {
				if parsed, err := strconv.ParseFloat(strings.TrimPrefix(p, "q="), 64); err == nil {
					q = parsed
				}
			}
		}
		if q > 0 && tag != "" {
			prefs = append(prefs, langPref{tag: tag, q: q})
		}
	}
	sort.SliceStable(prefs, func(i, j int) bool { return prefs[i].q > prefs[j].q })

	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, pref := range prefs {
		if _, ok := b.messages[pref.tag]; ok {
			return pref.tag
		}
		if base, _, ok := strings.Cut(pref.tag, "-"); ok {
			if _, ok := b.messages[base]; ok {
				return base
			}
		}
	}
	return b.fallback
}

// Locale returns the active request locale stored by Bundle.Middleware() (default "en").
func Locale(ctx *forest.Ctx) string {
	if loc, ok := forest.GetAs[string](ctx, localeCtxKey); ok && loc != "" {
		return loc
	}
	return "en"
}

// T translates key using the DI-registered *Bundle and the active locale on ctx.
func T(ctx *forest.Ctx, key string, vars ...map[string]any) string {
	b, err := forest.Inject[*Bundle](ctx)
	if err != nil || b == nil {
		return key
	}
	return b.T(Locale(ctx), key, vars...)
}

// TN translates a pluralized key using the DI-registered *Bundle and active locale on ctx.
func TN(ctx *forest.Ctx, key string, count int, vars ...map[string]any) string {
	b, err := forest.Inject[*Bundle](ctx)
	if err != nil || b == nil {
		return key
	}
	return b.TN(Locale(ctx), key, count, vars...)
}

// Module creates a global Forest I18nModule providing *Bundle into DI.
func Module(b *Bundle) *forest.Module {
	if b == nil {
		b = NewBundle("en")
	}
	return forest.NewModule("i18n").
		Global().
		Providers(forest.Value(b))
}

func normalizeLocale(s string) string {
	s = strings.ToLower(strings.TrimSpace(strings.ReplaceAll(s, "_", "-")))
	return s
}

func flattenMap(prefix string, in map[string]any, out map[string]string) {
	for k, v := range in {
		fullKey := k
		if prefix != "" {
			fullKey = prefix + "." + k
		}
		switch tv := v.(type) {
		case map[string]any:
			flattenMap(fullKey, tv, out)
		case string:
			out[fullKey] = tv
		default:
			out[fullKey] = fmt.Sprint(tv)
		}
	}
}

func interpolate(tmpl string, vars map[string]any) string {
	out := tmpl
	for k, v := range vars {
		val := fmt.Sprint(v)
		out = strings.ReplaceAll(out, "{"+k+"}", val)
		out = strings.ReplaceAll(out, ":"+k, val)
	}
	return out
}
