package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/nuulabhq/goforest/mcp/scaffold"
)

// Keep suggested project names and module paths portable, as in the CLI playground.
var (
	projectName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)
	modulePart  = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)
)

func checkModulePath(path string) error {
	if path == "github.com/nuulabhq/goforest" {
		return fmt.Errorf("choose a module path distinct from Forest itself")
	}
	if path == "" || len(path) > 255 || path[0] == '-' || path[0] == '_' {
		return fmt.Errorf("use a module path such as example.org/team/ranger")
	}
	for _, part := range strings.Split(path, "/") {
		if !modulePart.MatchString(part) {
			return fmt.Errorf("use a plain Go import path such as example.org/team/ranger")
		}
	}
	return nil
}

type starterWizard struct {
	in  *bufio.Scanner
	out io.Writer
}

func (w starterWizard) ask(prompt, fallback string, validate func(string) error) (string, error) {
	for {
		fmt.Fprint(w.out, prompt)
		if fallback != "" {
			fmt.Fprintf(w.out, " [%s]", fallback)
		}
		fmt.Fprint(w.out, " ")
		if !w.in.Scan() {
			if err := w.in.Err(); err != nil {
				return "", err
			}
			return "", fmt.Errorf("input ended before confirmation, no files written")
		}
		answer := strings.TrimSpace(w.in.Text())
		if answer == "" {
			answer = fallback
		}
		if err := validate(answer); err != nil {
			fmt.Fprintln(w.out, err)
			continue
		}
		return answer, nil
	}
}

type optionQuestion struct {
	key, label string
	options    []string
	value      *string
}

func (p *projectOptions) choices() []optionQuestion {
	return []optionQuestion{
		{"database", "Database", []string{"none", "sqlite", "postgres", "mysql"}, &p.Database},
		{"orm", "Query layer", []string{"forest", "sql"}, &p.ORM},
		{"auth", "Authentication", []string{"none", "jwt", "api-key"}, &p.Auth},
		{"frontend", "Frontend", []string{"none", "html", "vue", "react", "noxid"}, &p.Frontend},
	}
}

func (w starterWizard) choose(q optionQuestion) error {
	list := strings.Join(q.options, ", ")
	value, err := w.ask(q.label+" ("+list+")?", *q.value, func(s string) error {
		if !slices.Contains(q.options, strings.ToLower(s)) {
			return fmt.Errorf("choose %s", list)
		}
		return nil
	})
	if err == nil {
		*q.value = strings.ToLower(value)
	}
	return err
}

func (w starterWizard) confirm(prompt string, yes bool) (bool, error) {
	choices := " [y/N]"
	if yes {
		choices = " [Y/n]"
	}
	answer, err := w.ask(prompt+choices, "", func(s string) error {
		switch strings.ToLower(s) {
		case "", "y", "yes", "n", "no":
			return nil
		}
		return fmt.Errorf("answer yes or no")
	})
	if err != nil {
		return false, err
	}
	if answer == "" {
		return yes, nil
	}
	return strings.HasPrefix(strings.ToLower(answer), "y"), nil
}

func runNewWizard(cmd *cobra.Command, p projectOptions) error {
	if p.Module != "" {
		if err := checkModulePath(p.Module); err != nil {
			return err
		}
	}
	out := cmd.OutOrStdout()
	w := starterWizard{bufio.NewScanner(cmd.InOrStdin()), out}
	fmt.Fprintln(out, "🌲 Create a Forest project. Press Enter to accept a default.")
	if !cmd.Flags().Changed("starter") {
		_, err := w.ask("Which starter?  1) HTTP API  2) MCP server  3) Minimal net/http", "api", func(s string) error {
			switch strings.ToLower(s) {
			case "1", "api":
				p.Starter = "api"
			case "2", "mcp":
				p.Starter = "mcp"
			case "3", "minimal":
				p.Starter = "minimal"
			default:
				return fmt.Errorf("choose 1 for api, 2 for mcp or 3 for minimal")
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	name, err := w.ask("Project name?", "", func(s string) error {
		if p.Starter == "mcp" {
			if err := scaffold.ValidateName(s); err != nil {
				return err
			}
		}
		if !projectName.MatchString(s) || !filepath.IsLocal(s) {
			return fmt.Errorf("use up to 80 letters, digits, hyphens or underscores, starting with a letter or number")
		}
		if _, err := os.Lstat(s); err == nil {
			return fmt.Errorf("%q already exists, choose a new directory name", s)
		} else if !os.IsNotExist(err) {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	p.Name = name
	if p.Module == "" {
		p.Module, err = w.ask("Go module path?", name, checkModulePath)
		if err != nil {
			return err
		}
	}
	if p.Starter != "mcp" {
		if !cmd.Flags().Changed("port") {
			_, err = w.ask("Default HTTP port?", strconv.Itoa(defaultHTTPPort), func(s string) error {
				n, err := strconv.ParseUint(s, 10, 16)
				if err != nil || n == 0 {
					return fmt.Errorf("enter a port from 1 to 65535")
				}
				p.Port = int(n)
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	if p.Starter == "api" {
		for _, q := range p.choices() {
			if cmd.Flags().Changed(q.key) || (q.key == "orm" && p.Database == "none") {
				continue
			}
			if err := w.choose(q); err != nil {
				return err
			}
		}
		if !cmd.Flags().Changed("docker") {
			p.Docker, err = w.confirm("Include Docker and Compose?", false)
			if err != nil {
				return err
			}
		}
	}
	if err := p.validate(cmd); err != nil {
		return err
	}
	fmt.Fprintf(out, "\nDirectory  ./%s\nModule     %s\n", p.Name, p.Module)
	if p.Starter == "mcp" {
		fmt.Fprintln(out, "MCP server with example tools and tests")
	} else if p.Starter == "minimal" {
		fmt.Fprintf(out, "Minimal net/http service on port %d\n", p.Port)
	} else {
		database := p.Database
		if database != "none" {
			database += " (" + p.ORM + ")"
		}
		fmt.Fprintf(out, "HTTP API   port %d\nDatabase   %s\nAuth       %s\nFrontend   %s\nDocker     %t\n", p.Port, database, p.Auth, p.Frontend, p.Docker)
	}
	if preview, _ := cmd.Flags().GetBool("dry-run"); preview {
		return p.create(cmd, name, true)
	}
	confirmed, err := w.confirm("Create this project?", true)
	if err != nil {
		return err
	}
	if !confirmed {
		fmt.Fprintln(out, "Cancelled. No files written.")
		return nil
	}
	return p.create(cmd, name, true)
}
