package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nuulabhq/goforest/internal/apicatalog"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/spf13/cobra"
)

type apiInput struct {
	Budget  int    `json:"budget,omitempty"`
	Project string `json:"project,omitempty" jsonschema:"Go project under the workspace or . for the root. Its go.mod selects the default API."`
	Query   string `json:"query" jsonschema:"Qualified symbol (ai.GenerateText or forest.App.ListenContext), package or search terms"`
	Example *bool  `json:"example,omitempty" jsonschema:"Include a complete implementation with a test. Set true for a complete example, false for just the signature. Compact profiles default to false."`
	Version string `json:"version,omitempty" jsonschema:"Explicit checkout or exact release such as v0.5.0. Required for replacements or a Go workspace."`
	Limit   int    `json:"limit,omitempty" jsonschema:"Results per page (default 5 and maximum 10)"`
	Offset  int    `json:"offset,omitempty" jsonschema:"Start index from next_offset. Default 0."`
}

type apiOutput struct {
	Truncated       bool               `json:"truncated,omitempty"`
	Module          string             `json:"module,omitempty"`
	Version         string             `json:"version"`
	Provenance      string             `json:"provenance" jsonschema:"source-tree, tag-snapshot or module-cache"`
	RequiredVersion string             `json:"required_version,omitempty" jsonschema:"Declared go.mod version. The build may use a different resolved dependency."`
	Replaced        bool               `json:"replaced"`
	Warning         string             `json:"warning,omitempty"`
	Results         []apiResult        `json:"results"`
	Implementation  *apiImplementation `json:"implementation,omitempty" jsonschema:"A complete CLI-bundled implementation for this edition. Review before copying into a new package."`
	Total           int                `json:"total"`
	NextOffset      int                `json:"next_offset,omitempty"`
}

type apiResult struct {
	Symbol     string              `json:"symbol"`
	ImportPath string              `json:"import_path"`
	Kind       string              `json:"kind"`
	Signature  string              `json:"signature"`
	Doc        string              `json:"doc,omitempty"`
	Source     string              `json:"source"`
	Example    *apicatalog.Example `json:"example,omitempty" jsonschema:"A real call expression in a Forest test, when available. It can depend on local variables."`
	Truncated  bool                `json:"truncated,omitempty"`
}

func newAPICmd() *cobra.Command {
	var source string
	var asJSON, example bool
	var in apiInput
	cmd := &cobra.Command{
		Use: "api <query>", Short: "Look up Forest API signatures, source locations and test examples offline",
		Long: "Search a qualified symbol, package or phrase. Supported exact names include a complete CLI-bundled implementation and test. The command never installs dependencies or runs project code.",
		Example: `  forest api mcp.AddTool --json
  forest api 'typed MCP tool' --example
  forest api ai.GenerateText --example=false
  forest api forest.App.ListenContext --version v0.5.0
  forest api 'tool approval' --api-dir /path/to/goforest --version checkout`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			in.Query = args[0]
			if cmd.Flags().Changed("example") {
				in.Example = &example
			}
			out, err := selectAPI(".", in.Version)
			if err != nil {
				return err
			}
			var edition apiEdition
			// Only the CLI can use its local module cache. An explicit API
			// directory confines both clients to that source and its snapshots.
			if source != "" || out.Module == frameworkPath {
				lib, err := loadAPI(cmp.Or(source, "."), out.Version)
				if err != nil {
					return err
				}
				edition = lib[out.Version]
			}
			if source == "" && edition.packages == nil {
				if out.Version == checkoutAPI {
					return errors.New("select a trusted Forest framework checkout with --api-dir")
				}
				edition, err = installedAPI(out.Version)
				if err != nil {
					return err
				}
			}
			out, err = edition.lookup(cmd.Context(), in, out)
			if err != nil {
				return err
			}
			if asJSON || in.Budget > 0 {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
			}
			out.print(cmd.OutOrStdout())
			if example && out.Implementation == nil {
				fmt.Fprintln(cmd.OutOrStdout(), "No complete example is available for these results in this edition.")
			}
			return nil
		},
	}
	addBudget(cmd, &in.Budget)
	f := cmd.Flags()
	f.StringVar(&source, "api-dir", "", "Trusted Forest framework source root with optional tagged API snapshots")
	f.StringVar(&in.Version, "version", "", "Use checkout or an exact Forest release such as v0.5.0")
	f.IntVar(&in.Limit, "limit", 5, "Number of symbols to return (1 to 10)")
	f.IntVar(&in.Offset, "offset", 0, "Zero-based starting index")
	f.BoolVar(&asJSON, "json", false, "Write signatures and provenance as JSON")
	f.BoolVar(&example, "example", false, "Include a full implementation for a package or phrase (automatic for supported exact names, --example=false to omit)")
	return cmd
}

func (out apiOutput) print(w io.Writer) {
	fmt.Fprintf(w, "Forest %s (%s) · %d matches\n", out.Version, out.Provenance, out.Total)
	if out.Warning != "" {
		fmt.Fprintln(w, out.Warning)
	}
	for _, row := range out.Results {
		fmt.Fprintf(w, "\n%s  %s\nimport %q\n%s\n", row.Symbol, row.Source, row.ImportPath, row.Signature)
		if row.Doc != "" {
			fmt.Fprintln(w, row.Doc)
		}
		if row.Truncated {
			fmt.Fprintln(w, "See source for the complete declaration or documentation.")
		}
		if ex := row.Example; ex != nil {
			fmt.Fprintf(w, "\n%s in %s\n%s\n", ex.Test, ex.File, ex.Code)
		}
	}
	if ex := out.Implementation; ex != nil {
		fmt.Fprintf(w, "\n%s\nCLI example from %s\n", ex.Title, ex.Source)
		for _, f := range ex.Files {
			fmt.Fprintf(w, "\n--- %s ---\n%s", f.Name, f.Code)
		}
		fmt.Fprintf(w, "\nIn a fresh module with the selected Forest dependency, run %s, %s and then %s\n", ex.Setup, ex.Test, ex.Run)
	}
	if out.NextOffset != 0 {
		fmt.Fprintf(w, "\nContinue with --offset %d\n", out.NextOffset)
	}
}

// Index only the trusted directory selected at process startup. A client can
// select a version or a project requirement but cannot send a filesystem path.
func (c *cliServer) registerAPI(srv *mcp.Server) error {
	lib, err := loadAPI(c.apiDir, "")
	if err != nil {
		return err
	}
	mcp.AddTool(srv, "forest_api", "Search Forest declarations and test calls. Exact names such as mcp.AddTool, forest.New and ai.GenerateText can include a complete implementation and test. Use example=true for a package or phrase. Dotted names are exact and case-sensitive. Check version, provenance, warning and total.", func(ctx context.Context, in apiInput) (apiOutput, error) {
		c.mu.Lock()
		dir, err := c.projectDir(in.Project, "info")
		var out apiOutput
		if err == nil {
			out, err = selectAPI(dir, in.Version)
		}
		c.mu.Unlock()
		if err != nil {
			return apiOutput{}, err
		}
		if c.compact && in.Example == nil {
			in.Example = new(bool)
		}
		return lib[out.Version].lookup(ctx, in, out)
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
	return nil
}

func (edition apiEdition) lookup(ctx context.Context, in apiInput, out apiOutput) (apiOutput, error) {
	if err := checkBudget(in.Budget); err != nil {
		return apiOutput{}, err
	}
	if len(edition.packages) == 0 {
		return apiOutput{}, errAPIUnavailable
	}
	q := strings.TrimSpace(in.Query)
	if q == "" || len(q) > 256 || strings.IndexFunc(q, unicode.IsControl) >= 0 || !utf8.ValidString(q) {
		return apiOutput{}, errors.New("use a Forest API query of 1 to 256 bytes")
	}
	if in.Limit == 0 {
		in.Limit = 5
	}
	if in.Limit < 1 || in.Limit > 10 || in.Offset < 0 {
		return apiOutput{}, errors.New("use an API limit from 1 to 10 and a nonnegative offset")
	}
	if q == frameworkPath || strings.HasPrefix(q, frameworkPath+".") || strings.HasPrefix(q, frameworkPath+"#") {
		q = "forest" + strings.TrimPrefix(q, frameworkPath)
	}
	q = strings.TrimPrefix(q, frameworkPath+"/")
	q = strings.ReplaceAll(q, "#", ".")
	words := strings.Fields(strings.ToLower(q))
	if len(words) == 0 || len(words) > 16 {
		return apiOutput{}, errors.New("use 1 to 16 API search terms")
	}
	type match struct {
		pkg    *apicatalog.Package
		symbol *apicatalog.Symbol
		rank   int
	}
	isPackage := slices.ContainsFunc(edition.packages, func(p apicatalog.Package) bool { return p.Meta.Key == q })
	var hits []match
	preferred := ""
	if in.Example != nil && *in.Example {
		preferred = edition.suggestExample(q, words)
	}
	for i := range edition.packages {
		if err := ctx.Err(); err != nil {
			return apiOutput{}, err
		}
		pkg := &edition.packages[i]
		if isPackage && pkg.Meta.Key != q {
			continue
		}
		for j := range pkg.Symbols {
			s := &pkg.Symbols[j]
			rank := apiRank(q, words, pkg.Meta, s)
			if preferred != "" && preferred == pkg.Meta.Key+"."+s.ID {
				rank = 7
			}
			if rank != 0 {
				hits = append(hits, match{pkg, s, rank})
			}
		}
	}
	// Source catalogs are ordered by package key then symbol name.
	slices.SortStableFunc(hits, func(a, b match) int { return cmp.Compare(b.rank, a.rank) })
	if in.Offset > len(hits) {
		return apiOutput{}, errors.New("API offset exceeds the result count")
	}
	end := min(len(hits), in.Offset+in.Limit)
	out.Provenance, out.Total = edition.provenance, len(hits)
	out.Results = make([]apiResult, 0, end-in.Offset)
	for _, h := range hits[in.Offset:end] {
		s := h.symbol
		row := apiResult{Symbol: h.pkg.Meta.Key + "." + s.ID, ImportPath: h.pkg.Meta.Path, Kind: s.Kind, Source: s.Source, Example: s.Use}
		row.Signature = clipAPI(s.Code, 3072, &row.Truncated)
		row.Doc = clipAPI(s.Doc, 1024, &row.Truncated)
		out.Results = append(out.Results, row)
		include := row.Symbol == q
		if in.Example != nil {
			include = *in.Example
		}
		if include && out.Implementation == nil {
			out.Implementation = edition.implementation(row.Symbol)
		}
	}
	if end < len(hits) {
		out.NextOffset = end
	}
	out.limit(in)
	return out, nil
}

func clipAPI(s string, n int, truncated *bool) string {
	if len(s) <= n {
		return s
	}
	*truncated = true
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// A miss on a qualified name must never quietly return a similarly named
// method or a function whose docs happen to mention the missing symbol.
func apiRank(q string, words []string, pkg apicatalog.Metadata, s *apicatalog.Symbol) int {
	name := pkg.Key + "." + s.ID
	switch {
	case name == q:
		return 6
	case s.ID == q:
		return 5
	case len(words) == 1 && strings.Contains(q, "."):
		return 0
	case q == pkg.Key:
		return 4
	}
	name = strings.ToLower(name)
	haystack := name + " " + strings.ToLower(s.Doc)
	rank := 3
	for _, word := range words {
		if !strings.Contains(haystack, word) {
			return 0
		}
		if !strings.Contains(name, word) {
			rank = 1
		}
	}
	return rank
}
