package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nuulabhq/goforest/mcp"
)

func TestDocsTools(t *testing.T) {
	dir := t.TempDir()
	page := "# Agent tools 🌲\n\n" + strings.Repeat("Café, 東京. ", 1000) + "Check mcp.AddTool for typed results.\n"
	if err := writeNewFiles(dir, map[string]string{
		"10-ai.md":       "# AI\n\nStart here. Agent tools and other topics.",
		"ai/01-tools.md": page,
		"ai/02-eval.md":  "# Evaluation\n\nCompare agent outputs.",
		"ai/03-stats.md": "# Usage\n\nMeasure costs.",
	}); err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer("forest", "test", nil)
	if err := registerDocs(srv, dir, "checkout"); err != nil {
		t.Fatal(err)
	}
	tc, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	tools, err := tc.ListTools(t.Context())
	if err != nil || len(tools) != 2 {
		t.Fatal(tools, err)
	}
	for _, tool := range tools {
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
			t.Fatal("expected local, read-only guide tools")
		}
	}
	// All lookups should use the snapshot even if a file is later replaced.
	if err := os.WriteFile(filepath.Join(dir, "ai/01-tools.md"), []byte("# private-value"), 0644); err != nil {
		t.Fatal(err)
	}
	const search = "forest_docs_search"
	const read = "forest_docs_read"
	var found docsSearchResult
	if err := tc.CallToolJSON(t.Context(), search, docsSearchInput{Query: "AGENT TOOLS", Limit: 1}, &found); err != nil || len(found.Results) != 1 || found.Results[0].Slug != "ai/tools" {
		t.Fatal(found, err)
	}
	if err := tc.CallToolJSON(t.Context(), search, docsSearchInput{Query: "mcp.AddTool"}, &found); err != nil || len(found.Results) == 0 {
		t.Fatal(found, err)
	}
	hit := found.Results[0]
	if hit.Slug != "ai/tools" || hit.Title != "Agent tools 🌲" || !strings.Contains(hit.Excerpt, "mcp.AddTool") || hit.Offset < 1000 || utf8.RuneCountInString(hit.Excerpt) > 320 {
		t.Fatal(hit)
	}
	var excerpt docsPage
	if err := tc.CallToolJSON(t.Context(), read, docsReadInput{Slug: hit.Slug, Offset: hit.Offset}, &excerpt); err != nil || !strings.Contains(excerpt.Text, "mcp.AddTool") {
		t.Fatal(err, excerpt.Text)
	}

	var rebuilt strings.Builder
	for offset := 0; ; {
		var got docsPage
		if err := tc.CallToolJSON(t.Context(), read, docsReadInput{Slug: hit.Slug, Offset: offset}, &got); err != nil {
			t.Fatal(err)
		}
		if got.Offset != offset || got.Total != utf8.RuneCountInString(page) || got.Title != hit.Title {
			t.Fatal("invalid page metadata")
		}
		rebuilt.WriteString(got.Text)
		if got.NextOffset == 0 {
			break
		}
		if got.NextOffset != offset+8000 {
			t.Fatalf("invalid next offset %d", got.NextOffset)
		}
		offset = got.NextOffset
	}
	if rebuilt.String() != page {
		t.Fatal("page boundaries lost text")
	}
	for _, input := range []docsReadInput{
		{Slug: "../go.mod"}, {Slug: "/ai/tools"}, {Slug: "ai/01-tools.md"}, {Slug: "ai/tools", Offset: -1}, {Slug: "ai/tools", Offset: 99999999}, {Slug: "ai/tools", Limit: 20001}, {Slug: "ai/tools", Limit: -1},
	} {
		if err := tc.CallToolJSON(t.Context(), read, input, nil); err == nil {
			t.Errorf("accepted %+v", input)
		}
	}
	for _, q := range []docsSearchInput{
		{Query: "  "}, {Query: "$%_"}, {Query: strings.Repeat("a", 257)}, {Query: "agent", Limit: -1}, {Query: "agent", Limit: 21},
	} {
		if err := tc.CallToolJSON(t.Context(), search, q, nil); err == nil {
			t.Errorf("accepted %+v", q)
		}
	}
	if err := tc.CallToolJSON(t.Context(), search, docsSearchInput{Query: "noresult"}, &found); err != nil || found.Results == nil || len(found.Results) != 0 {
		t.Fatal(err, found)
	}
}

func TestDocSourceBoundary(t *testing.T) {
	dir := t.TempDir()
	if _, err := loadGuides(dir); err == nil {
		t.Fatal("invalid docs root")
	}
	if err := writeNewFiles(dir, map[string]string{
		"11-safety.md":                "# Parent\n\nA public guide.",
		"21-link.md":                  "# Other\n\nPublic guide.",
		"safety/01-clients.md":        "# Clients\n\nAnother public guide.",
		"safety/02-not-a-guide.md":    "private-value",
		"safety/03-nul.md":            "# Contains NUL\x00private-value",
		"safety/.04-private.md":       "# private-value",
		"safety/clients/01-deeper.md": "# private-value",
		"unrelated/01-files.md":       "# private-value",
		".env":                        "private-value",
		"private.md":                  "# private-value",
		"09-overflow.md":              "# Large\n\n" + strings.Repeat("x", 256<<10),
	}); err != nil {
		t.Fatal(err)
	}
	external := t.TempDir()
	if err := writeNewFiles(external, map[string]string{"01-info.md": "# private-value"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(dir, "link")); err != nil {
		t.Skip("requires symlinks")
	}
	if err := os.Symlink(filepath.Join(external, "01-info.md"), filepath.Join(dir, "22-outside.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "private.md"), filepath.Join(dir, "23-inside.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadGuides(filepath.Join(dir, "link")); err == nil {
		t.Fatal("accepted symlinked guide root")
	}
	index, err := loadGuides(dir)
	if err != nil || len(index) != 3 || index["safety/clients"].title != "Clients" {
		t.Fatal(err, len(index))
	}
	for key, g := range index {
		if strings.Contains(g.text, "private-value") {
			t.Fatalf("unexpected text in %s", key)
		}
	}
	if err := writeNewFiles(dir, map[string]string{"12-safety.md": "# Duplicate\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := loadGuides(dir); err == nil {
		t.Fatal("accepted duplicate guide slug")
	}
}

func TestGuideSearchBounds(t *testing.T) {
	index := guideIndex{}
	for i := range 30 {
		index[fmt.Sprintf("guide/%02d", i)] = guide{title: "Matching", text: "Match", body: "match"}
	}
	for limit, want := range map[int]int{0: 5, 1: 1, 20: 20} {
		hits, err := index.search(t.Context(), docsSearchInput{Query: "match", Limit: limit})
		if err != nil || len(hits.Results) != want || hits.Results[0].Slug != "guide/00" {
			t.Fatal(err, hits)
		}
	}
	hits, err := index.search(t.Context(), docsSearchInput{Query: "guide/29", Limit: 1})
	if err != nil || len(hits.Results) != 1 || hits.Results[0].Slug != "guide/29" {
		t.Fatal(err, hits)
	}
}

func TestSearchRanksExamples(t *testing.T) {
	dir := t.TempDir()
	if err := writeNewFiles(dir, map[string]string{
		"01-api.md":    "# API\n\nRead about mcp.AddToolWithContext.",
		"02-guide.md":  "# Guide\n\nUse mcp.AddTool.",
		"03-cli.md":    "# CLI\n\nforest new weather --starter mcp",
		"04-build.md":  "# Build\n\nUse forest new example",
		"05-deploy.md": "# Deploy\n\nShip the app.",
	}); err != nil {
		t.Fatal(err)
	}
	index, err := loadGuides(dir)
	if err != nil {
		t.Fatal(err)
	}
	for query, slug := range map[string]string{
		"mcp.AddTool":              "guide",
		"forest new --starter mcp": "cli",
		"How do I deploy?":         "deploy",
	} {
		hits, err := index.search(t.Context(), docsSearchInput{Query: query, Limit: 1})
		if err != nil || len(hits.Results) != 1 || hits.Results[0].Slug != slug {
			t.Fatal(query, hits, err)
		}
	}
}
