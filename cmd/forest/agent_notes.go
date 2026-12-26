package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The rest of AGENTS.md belongs to the application. Replace exactly one
// delimited block and reject ambiguous or non-regular destinations.
func syncAgentNotes(dir string, p projectContext) error {
	const start = "<!-- forest:context -->"
	const end = "<!-- /forest:context -->"
	path := filepath.Join(dir, "AGENTS.md")
	var original string
	mode := os.FileMode(0644)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return errors.New("expected a regular AGENTS.md of at most 1 MiB")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		original = string(data)
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s\n## Forest project summary\n\n%s (%s)", start, p.Module, p.Kind)
	if p.ForestVersion != "" {
		fmt.Fprintf(&b, " requires Forest %s", p.ForestVersion)
	}
	b.WriteString(".")
	if p.ForestReplaced || apiWorkspace(dir) {
		b.WriteString(" Check the override before choosing --version checkout or an exact tag.")
	}
	b.WriteString("\n")
	for _, group := range []struct {
		label string
		items []string
	}{{"Modules", p.Modules}, {"Packages", p.InternalPackages}, {"Features", p.Features}} {
		if n := len(group.items); n > 0 {
			fmt.Fprintf(&b, "%s: %s", group.label, strings.Join(group.items[:min(n, 6)], ", "))
			if n > 6 {
				fmt.Fprintf(&b, " (+%d more)", n-6)
			}
			b.WriteString("\n")
		}
	}
	if p.Truncated {
		b.WriteString("Partial layout. Check directories locally.\n")
	}
	b.WriteString("\nEdit known Go files directly. For unfamiliar code pick one lookup, forest context --task \"<change>\" --brief or forest_context with brief=true.")
	if p.Kind == "api" {
		b.WriteString(" Preview new CRUD with forest g resource Order --validation --pagination --tests --dry-run (v0.6+).")
	}
	b.WriteString(" Verify trusted code once with forest test --agent or forest_test. Keep credentials private.\n" + end)
	text := original
	if strings.Contains(text, start) || strings.Contains(text, end) {
		if strings.Count(text, start) != 1 || strings.Count(text, end) != 1 || strings.Index(text, end) < strings.Index(text, start) {
			return errors.New("ambiguous Forest context markers in AGENTS.md")
		}
		text = text[:strings.Index(text, start)] + b.String() + text[strings.Index(text, end)+len(end):]
	} else {
		if text != "" {
			text += "\n\n"
		}
		text += b.String() + "\n"
	}
	if text == original {
		return nil
	}
	file, err := os.CreateTemp(dir, ".forest-notes-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(mode); err == nil {
		_, err = file.WriteString(text)
	}
	if e := file.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
