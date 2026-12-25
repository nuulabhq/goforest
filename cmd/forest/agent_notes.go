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
	fmt.Fprintf(&b, "%s\n## Forest project summary\n\nModule %s (%s).", start, p.Module, p.Kind)
	if p.ForestVersion != "" {
		fmt.Fprintf(&b, " Declared Forest dependency %s.", p.ForestVersion)
	}
	if p.ForestReplaced {
		b.WriteString(" Check go.mod for an override before using the tagged reference.")
	}
	b.WriteString("\n")
	for _, group := range []struct {
		label string
		items []string
	}{{"Modules", p.Modules}, {"Internal packages", p.InternalPackages}, {"Features", p.Features}} {
		if len(group.items) > 0 {
			fmt.Fprintf(&b, "\n%s include %s.\n", group.label, strings.Join(group.items, ", "))
		}
	}
	if p.Truncated {
		b.WriteString("\nInspection was incomplete. Check the project layout locally.\n")
	}
	b.WriteString("\nLocate code with forest context --task \"<change>\" or forest_context. Use forest recipe for a pattern, forest api <symbol> --budget 250 for signatures and forest doctor --budget 300 for diagnostics. In a trusted app run forest test --agent (go test -race ./...). Keep credentials out of tool arguments.\n" + end)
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
