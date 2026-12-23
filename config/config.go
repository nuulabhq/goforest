// Package config provides typed YAML/JSON/.env/environment configuration loading,
// ${VAR} interpolation, namespaced module configs, and ConditionalModule support
// for Forest applications (NestJS @nestjs/config style).
package config

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/nuulabhq/goforest"
)

// Options controls how configuration is loaded.
type Options struct {
	// Files lists optional YAML (.yaml/.yml) or JSON (.json) config files loaded first
	// (missing files are ignored unless RequiredFiles is true).
	Files []string
	// RequiredFiles causes missing files listed in Files to return an error.
	RequiredFiles bool
	// EnvFiles lists .env files to load in order (missing files are ignored).
	// Defaults to [".env"].
	EnvFiles []string
	// Prefix is optionally prepended to env var names (e.g. "FOREST_").
	Prefix string
	// OverrideEnv overwrites already-set process env vars when reading .env files.
	OverrideEnv bool
	// DisableExpand disables ${VAR} / ${VAR:-default} interpolation in .env values.
	DisableExpand bool
}

// Load parses YAML/JSON files (if specified), .env files (if present), and
// process environment variables into a typed struct T (with precedence:
// Process Env > .env > YAML/JSON > struct `default:"..."` tags), and validates T.
func Load[T any](opts ...Options) (*T, error) {
	var opt Options
	if len(opts) > 0 {
		opt = opts[0]
	} else {
		opt.EnvFiles = []string{".env"}
	}

	var cfg T

	// 1. Load optional YAML / JSON config files (lowest file layer before env overrides)
	for _, path := range opt.Files {
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) && !opt.RequiredFiles {
				continue
			}
			return nil, fmt.Errorf("config: reading %s: %w", path, err)
		}
		ext := strings.ToLower(filepath.Ext(path))
		switch ext {
		case ".json":
			if err := json.Unmarshal(raw, &cfg); err != nil {
				return nil, fmt.Errorf("config: parsing JSON %s: %w", path, err)
			}
		default:
			if err := yaml.Unmarshal(raw, &cfg); err != nil {
				return nil, fmt.Errorf("config: parsing YAML %s: %w", path, err)
			}
		}
	}

	// 2. Parse .env files
	fileVars := make(map[string]string)
	for _, path := range opt.EnvFiles {
		parsed, err := parseEnvFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("config: reading %s: %w", path, err)
		}
		for k, v := range parsed {
			fileVars[k] = v
		}
	}

	// Expand ${VAR} and ${VAR:-default} references inside .env values
	if !opt.DisableExpand && len(fileVars) > 0 {
		expandEnvMap(fileVars)
	}

	lookup := func(key string) (string, bool) {
		full := opt.Prefix + key
		if !opt.OverrideEnv {
			if v, ok := os.LookupEnv(full); ok {
				return v, true
			}
		}
		if v, ok := fileVars[full]; ok {
			return v, true
		}
		if opt.OverrideEnv {
			if v, ok := os.LookupEnv(full); ok {
				return v, true
			}
		}
		return "", false
	}

	// 3. Apply env vars & default tags (preserving non-zero YAML/JSON values when env isn't set)
	if err := bindStruct(reflect.ValueOf(&cfg).Elem(), lookup); err != nil {
		return nil, err
	}
	if err := forest.Validate(&cfg); err != nil {
		return nil, fmt.Errorf("config: validation failed: %w", err)
	}
	return &cfg, nil
}

// Module creates a global Forest Module that loads *T and registers it in DI.
func Module[T any](opts ...Options) *forest.Module {
	return forest.NewModule("config").
		Global().
		Providers(forest.Factory(func(_ *forest.Container) (*T, error) {
			return Load[T](opts...)
		}))
}

// RegisterAs creates a named, feature-scoped configuration module (NestJS registerAs /
// ConfigModule.forFeature equivalent) using prefix (e.g. "DB_" -> DB_HOST, DB_PORT).
func RegisterAs[T any](namespace string, opts ...Options) *forest.Module {
	var opt Options
	if len(opts) > 0 {
		opt = opts[0]
	} else {
		opt.EnvFiles = []string{".env"}
	}
	if opt.Prefix == "" && namespace != "" {
		opt.Prefix = strings.ToUpper(namespace) + "_"
	}
	return forest.NewModule("config:" + namespace).
		Global().
		Providers(forest.Factory(func(_ *forest.Container) (*T, error) {
			return Load[T](opt)
		}))
}

// ConditionalModule returns mod if predicate is true (or if env var key equals wantVal),
// otherwise returns nil (which forest.Module.Imports safely ignores).
// Matches NestJS ConditionalModule.registerWhen().
func ConditionalModule(envKey, wantVal string, mod *forest.Module) *forest.Module {
	v, ok := os.LookupEnv(envKey)
	if !ok {
		return nil
	}
	if wantVal == "" {
		if strings.EqualFold(v, "true") || v == "1" {
			return mod
		}
		return nil
	}
	if v == wantVal {
		return mod
	}
	return nil
}

// ConditionalWhen returns mod only when condition is true.
func ConditionalWhen(condition bool, mod *forest.Module) *forest.Module {
	if condition {
		return mod
	}
	return nil
}

var expandRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

func expandEnvMap(m map[string]string) {
	// Two passes handle chained references like BASE_URL -> API_URL=${BASE_URL}/v1
	for range 2 {
		for k, v := range m {
			if !strings.Contains(v, "${") {
				continue
			}
			m[k] = expandRe.ReplaceAllStringFunc(v, func(match string) string {
				sub := expandRe.FindStringSubmatch(match)
				if len(sub) < 2 {
					return match
				}
				varName := sub[1]
				fallback := ""
				if len(sub) >= 3 {
					fallback = sub[2]
				}
				if envVal, ok := os.LookupEnv(varName); ok && envVal != "" {
					return envVal
				}
				if fileVal, ok := m[varName]; ok && fileVal != "" {
					return fileVal
				}
				return fallback
			})
		}
	}
}

func bindStruct(rv reflect.Value, lookup func(string) (string, bool)) error {
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		if !sf.IsExported() {
			continue
		}
		fv := rv.Field(i)
		if fv.Kind() == reflect.Struct && !(sf.Type.PkgPath() == "time" && sf.Type.Name() == "Time") {
			if err := bindStruct(fv, lookup); err != nil {
				return err
			}
			continue
		}

		envKey := sf.Tag.Get("env")
		if envKey == "" {
			envKey = toUpperSnake(sf.Name)
		}
		raw, ok := lookup(envKey)
		if !ok || raw == "" {
			// Only apply default tag if the field is still zero (so YAML/JSON values are preserved!)
			if fv.IsZero() {
				if def, hasDef := sf.Tag.Lookup("default"); hasDef {
					raw = def
					ok = true
				}
			}
		}
		if !ok {
			if sf.Tag.Get("required") == "true" && fv.IsZero() {
				return fmt.Errorf("config: missing required environment variable %s", envKey)
			}
			continue
		}
		if err := setConfigField(fv, raw); err != nil {
			return fmt.Errorf("config: field %s (%s): %w", sf.Name, envKey, err)
		}
	}
	return nil
}

func setConfigField(fv reflect.Value, raw string) error {
	if fv.Type() == reflect.TypeOf(time.Duration(0)) {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return err
		}
		fv.SetInt(int64(d))
		return nil
	}
	switch fv.Kind() {
	case reflect.String:
		fv.SetString(raw)
	case reflect.Bool:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return err
		}
		fv.SetBool(b)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(raw, 10, fv.Type().Bits())
		if err != nil {
			return err
		}
		fv.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(raw, 10, fv.Type().Bits())
		if err != nil {
			return err
		}
		fv.SetUint(n)
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(raw, fv.Type().Bits())
		if err != nil {
			return err
		}
		fv.SetFloat(n)
	case reflect.Slice:
		if fv.Type().Elem().Kind() == reflect.String {
			parts := strings.Split(raw, ",")
			out := make([]string, 0, len(parts))
			for _, p := range parts {
				if s := strings.TrimSpace(p); s != "" {
					out = append(out, s)
				}
			}
			fv.Set(reflect.ValueOf(out))
			return nil
		}
		return fmt.Errorf("unsupported slice element type %v", fv.Type().Elem())
	default:
		return fmt.Errorf("unsupported config type %v", fv.Type())
	}
	return nil
}

func parseEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := make(map[string]string)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		}
		out[k] = v
	}
	return out, sc.Err()
}

func toUpperSnake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if i > 0 && r >= 'A' && r <= 'Z' {
			prev := s[i-1]
			if prev >= 'a' && prev <= 'z' {
				b.WriteByte('_')
			}
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}
