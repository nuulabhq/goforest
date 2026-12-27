package security

import (
	"encoding/json"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// Dependency is an exact version declared in package metadata. Inventorying
// these versions does not fetch, resolve, or inspect dependencies' source.
type Dependency struct {
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	File      string `json:"file"`
}

var npmName = regexp.MustCompile(`^(@[A-Za-z0-9][A-Za-z0-9_.-]*/)?[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func (r *Report) metadata(file, text string) {
	// Report each concern once per file. A large set of version ranges
	// must not exhaust the findings budget before a lifecycle hook is seen.
	reported := make(map[string]bool)
	for _, finding := range r.Findings {
		if finding.File == file {
			reported[finding.Code] = true
		}
	}
	flag := func(severity, code, message string) {
		if reported[code] {
			return
		}
		reported[code] = true
		r.add(Finding{Severity: severity, Code: code, File: file, Message: message})
	}
	invalid := func() { flag(Block, "metadata.invalid", "Cannot inspect malformed or unsupported package metadata.") }
	record := func(eco, name, version string) {
		// Check parsed fields as JSON and Go escapes may hide credentials
		// from the initial scan of raw source. Never copy them into reports.
		if credential.MatchString(name) || credential.MatchString(version) {
			flag(Block, "source.secret", "Possible embedded credential in dependency metadata.")
			return
		}
		if eco == "npm" {
			switch {
			case localNPMRef(version):
				flag(Review, "npm.link", "Review linked package sources separately.")
				return
			case !validNPMDependency(name, version):
				flag(Review, "npm.unresolved", "Check dependencies without exact registry versions against a reviewed lockfile.")
				return
			}
		}
		if len(r.Dependencies) >= maxDependencies {
			flag(Block, "dependency.limit", "Too many dependencies to inspect.")
			return
		}
		r.Dependencies = append(r.Dependencies, Dependency{eco, name, version, file})
	}
	if path.Base(file) == "go.mod" {
		m, err := modfile.Parse(file, []byte(text), nil)
		if err != nil || m.Module == nil {
			invalid()
			return
		}
		if len(m.Replace) > 0 {
			flag(Review, "go.replace", "Check module replacements separately. Declared versions may differ from the compiled code.")
		}
		if len(m.Tool) > 0 || m.Toolchain != nil {
			flag(Review, "go.toolchain", "Review the requested tools or Go toolchain before building.")
		}
		external := false
		for _, dep := range m.Require {
			if module.Check(dep.Mod.Path, dep.Mod.Version) != nil {
				invalid()
				return
			}
			record("Go", dep.Mod.Path, dep.Mod.Version)
			if !dep.Indirect && dep.Mod.Path != "github.com/nuulabhq/goforest" {
				external = true
			}
		}
		if external {
			flag(Review, "go.dependencies", "Review the direct third-party modules and the application's final dependency graph.")
		}
		return
	}

	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	value, ok := npmValue(d, 0)
	doc, object := value.(npmObject)
	if _, err := d.Token(); !ok || !object || err != io.EOF {
		invalid()
		return
	}
	if path.Base(file) == "package.json" {
		for _, field := range []string{"scripts", "dependencies", "devDependencies", "optionalDependencies", "peerDependencies"} {
			raw, exists := doc[field]
			if !exists {
				continue
			}
			entries, ok := raw.(npmObject)
			if !ok {
				invalid()
				return
			}
			for _, name := range slices.Sorted(maps.Keys(entries)) {
				value, ok := entries[name].(string)
				if !ok {
					invalid()
					return
				}
				if field != "scripts" {
					record("npm", name, value)
					continue
				}
				switch name {
				case "preinstall", "install", "postinstall", "prepublish", "preprepare", "prepare", "postprepare", "prepack", "postpack", "dependencies":
					if strings.TrimSpace(value) != "" {
						flag(Block, "npm.lifecycle", "Package contains an automatic lifecycle script. Inspect it without running the package manager.")
					}
				}
			}
		}
		return
	}
	packages, ok := doc["packages"].(npmObject)
	if !ok {
		invalid()
		return
	}
	for _, key := range slices.Sorted(maps.Keys(packages)) {
		p, ok := packages[key].(npmObject)
		if !ok || !validLockFields(p) {
			invalid()
			return
		}
		if p["hasInstallScript"] == true {
			flag(Block, "npm.lifecycle", "Locked package declares an install script. Inspect the package separately.")
		}
		if key == "" {
			continue
		}
		resolved, _ := p["resolved"].(string)
		if p["link"] == true || localNPMRef(resolved) {
			flag(Review, "npm.link", "Review linked package sources separately.")
			continue
		}
		name, _ := p["name"].(string)
		if name == "" {
			// The key is a physical location. Preserve scoped package
			// names and use the innermost dependency for nested installs.
			location := "/" + key
			const marker = "/node_modules/"
			if i := strings.LastIndex(location, marker); i >= 0 {
				name = location[i+len(marker):]
			}
		}
		version, _ := p["version"].(string)
		record("npm", name, version)
	}
}

func localNPMRef(s string) bool {
	return strings.HasPrefix(s, "file:") || strings.HasPrefix(s, "link:") || strings.HasPrefix(s, "workspace:")
}

// Decode exact-case keys. Decoding into a Go struct would fold field names,
// and ordinary map decoding silently replaces duplicate keys.
type npmObject map[string]any

func npmValue(d *json.Decoder, depth int) (any, bool) {
	if depth > 128 {
		return nil, false
	}
	token, err := d.Token()
	if err != nil {
		return nil, false
	}
	switch token {
	case json.Delim('{'):
		obj := make(npmObject)
		for d.More() {
			k, err := d.Token()
			name, ok := k.(string)
			if _, duplicate := obj[name]; err != nil || !ok || duplicate {
				return nil, false
			}
			value, ok := npmValue(d, depth+1)
			if !ok {
				return nil, false
			}
			obj[name] = value
		}
		_, err = d.Token()
		return obj, err == nil
	case json.Delim('['):
		// No inventory field consumes arrays. Validate their contents
		// without retaining potentially large unrelated lists.
		for d.More() {
			if _, ok := npmValue(d, depth+1); !ok {
				return nil, false
			}
		}
		_, err = d.Token()
		return token, err == nil
	default:
		return token, true
	}
}

func validLockFields(p npmObject) bool {
	for _, key := range []string{"link", "hasInstallScript"} {
		if v, found := p[key]; found {
			if _, ok := v.(bool); !ok {
				return false
			}
		}
	}
	for _, key := range []string{"name", "version", "resolved"} {
		if v, found := p[key]; found {
			if _, ok := v.(string); !ok {
				return false
			}
		}
	}
	return true
}
