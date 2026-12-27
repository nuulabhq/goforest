// Package security inspects source without loading or running package code.
package security

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nuulabhq/goforest/plugin/manifest"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	Block  = "block"
	Review = "review"
	Pass   = "pass"
)

type Finding struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}

// Ruleset identifies the policy used to produce a report, independent of the
// version or trust tier of the code being inspected.
const Ruleset = "forest-source-v1"

type Report struct {
	SourceSHA256      string       `json:"source_sha256,omitempty"`
	Ruleset           string       `json:"ruleset"`
	Status            string       `json:"status"`
	Files             int          `json:"files"`
	Skipped           []string     `json:"skipped,omitempty"`
	Findings          []Finding    `json:"findings"`
	Dependencies      []Dependency `json:"dependencies,omitempty"`
	AdvisoriesChecked int          `json:"advisories_checked,omitempty"`
}

func (r *Report) add(f Finding) {
	if len(r.Findings) >= 100 {
		return
	}
	if len(r.Findings) == 99 {
		f = Finding{File: f.File, Severity: Block, Code: "scan.limit", Message: "Too many findings. Resolve these and scan again."}
	}
	if f.Severity == Block || r.Status == Pass {
		r.Status = f.Severity
	}
	r.Findings = append(r.Findings, f)
}

// Enforce rejects blocked or incomplete reports. Strict policy also rejects
// findings that require human review.
func (r Report) Enforce(strict bool) error {
	if r.Ruleset != Ruleset || r.Files == 0 {
		return errors.New("missing or incomplete security scan")
	}
	if r.Status == Pass || (r.Status == Review && !strict) {
		return nil
	}
	for _, f := range r.Findings {
		if f.Severity == r.Status {
			location := ""
			if f.File != "" {
				location = fmt.Sprintf(" in %q", f.File)
			}
			if f.Line > 0 {
				location += fmt.Sprintf(" (line %d)", f.Line)
			}
			return fmt.Errorf("security scan %s: %s%s: %s", r.Status, f.Code, location, f.Message)
		}
	}
	return errors.New("security scan failed")
}

var (
	hidden         = regexp.MustCompile("[\u202a-\u202e\u2066-\u2069\u200e\u200f\u061c]")
	credential     = regexp.MustCompile(`-----BEGIN ([A-Z0-9 ]+ )?PRIVATE KEY-----|\b(gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{60,}|AKIA[A-Z0-9]{16}|sk-(live-|proj-)?[A-Za-z0-9_-]{32,})\b`)
	jsExecute      = regexp.MustCompile(`(?i)\b(child_process|process\s*\.\s*(binding|dlopen)|Deno\s*\.\s*(Command|run)|Bun\s*\.\s*spawn)\b|\b(eval|Function)\s*\(`)
	jsHost         = regexp.MustCompile(`\b(process\s*\.\s*env|Deno\s*\.\s*env|localStorage|sessionStorage|document\.cookie|readFileSync|readFile|writeFileSync|writeFile)\b|["'](node:)?fs(/promises)?["']`)
	jsNetwork      = regexp.MustCompile(`\b(fetch|XMLHttpRequest|WebSocket|sendBeacon|axios)\b|["'](node:)?(http|https|net|tls|dgram)["']`)
	sqlProgram     = regexp.MustCompile(`(?i)\b(program|xp_cmdshell|load_file|load_extension|pg_read_file|pg_write_file|pg_ls_dir|dblink|outfile|dumpfile|infile)\b|\b(create\s+(or\s+replace\s+)?(function|extension|role|user|trigger|procedure)|grant|attach\s+database|alter\s+system|load\s+data)\b|\bcopy\s+[^;]+\s+(from|to)\s+'`)
	sqlDestructive = regexp.MustCompile(`(?i)\b(drop\s+(table|database|schema|column)|truncate|delete\s+from)\b`)
)

// Scan inspects a snapshot in a deterministic order. No program, package
// manager, module loader, or network service runs during a scan.
func Scan(files map[string]string) Report {
	r := Report{Ruleset: Ruleset, Status: Pass, Files: len(files), Findings: []Finding{}}
	if len(files) == 0 {
		r.add(Finding{Severity: Block, Code: "scan.empty", Message: "No source files to inspect."})
		return r
	}
	raw, plugin := files[manifest.Filename]
	var rollback *regexp.Regexp
	if plugin {
		if m, err := manifest.Parse([]byte(raw)); err == nil && m.Has("database") {
			// Limit the exemption to generated rollbacks on this ID's own physical tables.
			table := "[\"`]" + regexp.QuoteMeta(m.DatabasePrefix()) + "[a-zA-Z0-9_]+[\"`]"
			rollback = regexp.MustCompile("^(DROP TABLE " + table + "|ALTER TABLE " + table + " DROP COLUMN [\"`][a-zA-Z0-9_]+[\"`]);$")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if len(r.Findings) >= 100 {
			break
		}
		if credential.MatchString(name) || hidden.MatchString(name) {
			r.add(Finding{Severity: Block, Code: "source.path", Message: "The source path contains hidden controls or a possible credential."})
			continue
		}
		text := files[name]
		file := path.Base(name)
		add := func(sev, code, message string) {
			r.add(Finding{Severity: sev, Code: code, File: name, Message: message})
		}
		match := func(re *regexp.Regexp, sev, code, message string) {
			if idx := re.FindStringIndex(text); idx != nil {
				r.add(Finding{Severity: sev, Code: code, File: name, Line: 1 + strings.Count(text[:idx[0]], "\n"), Message: message})
			}
		}
		if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			add(Block, "source.invalid", "Cannot safely display or parse this source file.")
			continue
		}
		match(hidden, Block, "source.bidi", "Contains a hidden text direction control.")
		match(credential, Block, "source.secret", "Possible embedded credential. Remove and rotate any real secret.")
		switch file {
		case "binding.gyp":
			add(Block, "source.native", "Native npm build instructions require isolated review.")
			continue
		case "go.mod", "package.json", "package-lock.json", "npm-shrinkwrap.json":
			r.metadata(name, text)
			continue
		case "go.sum", "LICENSE", "README", "NOTICE", "CHANGELOG", ".gitignore", ".npmignore", ".editorconfig", ".prettierignore":
			continue
		}
		switch strings.ToLower(path.Ext(name)) {
		case ".go":
			for _, f := range scanGo(name, text) {
				r.add(f)
			}
		case ".ts", ".mts", ".cts", ".js", ".mjs", ".cjs", ".jsx", ".tsx":
			if plugin && strings.HasPrefix(name, "sdk/") {
				if !literalSDK(files, name) {
					add(Block, "sdk.executable", "Only Forest-generated literal SDK descriptors can ship inside plugins.")
				}
				continue
			}
			match(jsExecute, Block, "js.execute", "Contains process access, dynamic execution or native loading.")
			match(jsHost, Review, "js.host", "Review access to environment, files or browser data.")
			match(jsNetwork, Review, "js.network", "Review network requests and destinations.")
			if jsHost.MatchString(text) && jsNetwork.MatchString(text) {
				add(Review, "js.transfer", "Host access and network calls appear together. Inspect data flows.")
			}
		case ".sql":
			match(sqlProgram, Block, "sql.privileged", "Contains a privileged SQL operation, file access or external program.")
			// Only the normal generated rollback may drop plugin tables.
			up, down, _ := strings.Cut(strings.ReplaceAll(text, "\r\n", "\n"), "\n-- +migrate Down\n")
			if sqlDestructive.MatchString(up) || (sqlDestructive.MatchString(down) && !generatedRollback(name, down, rollback)) {
				add(Review, "sql.destructive", "Review a potentially destructive migration before applying SQL.")
			}
		case ".c", ".cc", ".cpp", ".cxx", ".h", ".s", ".so", ".dll", ".node", ".dylib", ".wasm", ".exe", ".a", ".syso", ".o":
			add(Block, "source.native", "Native or binary build input requires isolated review.")
		case ".json", ".md", ".txt", ".yaml", ".yml", ".toml", ".css", ".map", ".lock", ".sum", ".rst":
		default:
			add(Review, "source.unknown", "No language-specific rules for this file. Review it manually.")
		}
	}
	return r
}

func literalSDK(files map[string]string, name string) bool {
	var data, prefix, suffix string
	switch name {
	case "sdk/actions.ts":
		data = files["sdk/actions.json"]
		prefix = "// Code generated by forest plugin sync. DO NOT EDIT.\nexport const plugin = "
		suffix = " as const\n"
	case "sdk/forest.generated.ts":
		data = files["sdk/forest.schema.json"]
		prefix = "// Code generated by forest. DO NOT EDIT.\nexport const schema = "
		suffix = " as const\nexport type Database = typeof schema\n"
	default:
		return false
	}
	data = strings.TrimSpace(data)
	return strings.HasPrefix(data, "{") && json.Valid([]byte(data)) && files[name] == prefix+data+suffix
}

func generatedRollback(name, down string, rule *regexp.Regexp) bool {
	if rule == nil || !strings.HasPrefix(name, "migrations/") {
		return false
	}
	for line := range strings.SplitSeq(down, "\n") {
		if line != "" && !rule.MatchString(line) {
			return false
		}
	}
	return true
}
