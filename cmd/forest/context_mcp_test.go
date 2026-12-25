package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestMCPContextAndDocPermissions(t *testing.T) {
	workspace := t.TempDir()
	if err := writeNewFiles(workspace, map[string]string{
		"go.mod":      "module example.org/root\n",
		"camp/go.mod": "module example.org/camp\n",
		"camp/main.go": `package main
import "github.com/nuulabhq/goforest/mcp"
func main(){ panic("private-value"); mcp.NewServer() }`,
		"camp/.env":       "API_KEY=private-value",
		"01-workspace.md": "# Workspace\n\nPrivate project content",
	}); err != nil {
		t.Fatal(err)
	}
	docs := t.TempDir()
	if err := writeNewFiles(docs, map[string]string{"01-agents.md": "# Agent tools\n\nUse mcp.AddTool."}); err != nil {
		t.Fatal(err)
	}
	if _, err := (&cliServer{root: workspace, docsDir: t.TempDir()}).server(); err == nil {
		t.Fatal("server silently accepted an invalid docs root")
	}
	for _, dir := range []string{"", docs} {
		srv, err := (&cliServer{root: workspace, readOnly: true, docsDir: dir}).server()
		if err != nil {
			t.Fatal(err)
		}
		tc, err := mcp.NewTestClient(t.Context(), srv)
		if err != nil {
			t.Fatal(err)
		}
		defer tc.Close()
		tools, err := tc.ListTools(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range tools {
			names = append(names, tool.Name)
			if tool.Name == "forest_context" || strings.HasPrefix(tool.Name, "forest_docs_") {
				if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
					t.Fatalf("%s should be local and read-only", tool.Name)
				}
			}
		}
		if !slices.Contains(names, "forest_context") || slices.Contains(names, "forest_test") || slices.Contains(names, "forest_new") {
			t.Fatal(names)
		}
		for _, tool := range []string{"forest_docs_search", "forest_docs_read"} {
			if slices.Contains(names, tool) != (dir != "") {
				t.Fatalf("unexpected documentation tool permissions: %v", names)
			}
		}
		var root, camp projectContext
		if err := tc.CallToolJSON(t.Context(), "forest_context", projectInput{}, &root); err != nil || root.Module != "example.org/root" {
			t.Fatal(root, err)
		}
		if err := tc.CallToolJSON(t.Context(), "forest_context", projectInput{Project: "camp"}, &camp); err != nil || camp.Module != "example.org/camp" || camp.Kind != "mcp" || !slices.Equal(camp.Features, []string{"mcp"}) {
			t.Fatal(camp, err)
		}
		for _, invalid := range []string{"../other", "camp/main.go", docs} {
			if err := tc.CallToolJSON(t.Context(), "forest_context", projectInput{Project: invalid}, nil); err == nil {
				t.Fatalf("accepted invalid project %q", invalid)
			}
		}
		if dir == "" {
			continue
		}
		var hits docsSearchResult
		if err := tc.CallToolJSON(t.Context(), "forest_docs_search", docsSearchInput{Query: "mcp.AddTool"}, &hits); err != nil || len(hits.Results) != 1 || hits.Results[0].Slug != "agents" {
			t.Fatal(hits, err)
		}
		var page docsPage
		if err := tc.CallToolJSON(t.Context(), "forest_docs_read", docsReadInput{Slug: hits.Results[0].Slug}, &page); err != nil || !strings.Contains(page.Text, "mcp.AddTool") {
			t.Fatal(page, err)
		}
		if err := tc.CallToolJSON(t.Context(), "forest_docs_read", docsReadInput{Slug: "workspace"}, nil); err == nil {
			t.Fatal("indexed a guide from the user's project")
		}
		if err := os.Symlink(filepath.Join(workspace, "camp"), filepath.Join(workspace, "linked")); err == nil {
			if err := tc.CallToolJSON(t.Context(), "forest_context", projectInput{Project: "linked"}, nil); err == nil {
				t.Fatal("accepted a symlinked project")
			}
		}
	}
}
