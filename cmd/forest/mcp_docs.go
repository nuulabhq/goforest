package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nuulabhq/goforest/mcp"
)

type docsSearchInput struct {
	Query string `json:"query" jsonschema:"Forest topic, command or symbol. Up to 256 characters and 24 distinct terms."`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum guides to return. Default 5, maximum 20."`
}
type docsHit struct {
	Slug    string `json:"slug"`
	Title   string `json:"title"`
	Excerpt string `json:"excerpt"`
	Offset  int    `json:"offset" jsonschema:"Start of the excerpt in Unicode characters. Pass this with slug to forest_docs_read."`
}
type docsSearchResult struct {
	Version string    `json:"version,omitempty"`
	Results []docsHit `json:"results"`
}
type docsReadInput struct {
	Slug   string `json:"slug" jsonschema:"Exact guide slug from forest_docs_search, e.g. orm-data/pagination"`
	Offset int    `json:"offset,omitempty" jsonschema:"Zero-based Unicode character offset, initially 0."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Characters to return. Default 8000, maximum 20000."`
}
type docsPage struct {
	Version    string `json:"version,omitempty"`
	Slug       string `json:"slug"`
	Title      string `json:"title"`
	Text       string `json:"text"`
	Offset     int    `json:"offset"`
	Total      int    `json:"total"`
	NextOffset int    `json:"next_offset,omitempty" jsonschema:"Pass as offset for the next page. Absent at the end."`
}

type guide struct {
	title, text    string
	headline, body string // folded for search
}
type guideIndex map[string]guide

// Index a snapshot once from the operator's selected checkout. Neither tool
// ever opens a filename from the client or from links in a Markdown document.
func registerDocs(srv *mcp.Server, dir string, edition string) error {
	if edition == "" {
		edition = "checkout"
	}
	if edition != "checkout" && !forestRequirement.MatchString(edition) {
		return errors.New("use checkout or an exact release for --docs-version")
	}
	index, err := loadGuides(dir)
	if err != nil {
		return err
	}
	mcp.AddTool(srv, "forest_docs_search", "Find Forest guides in the operator-selected local documentation. Use a returned slug with forest_docs_read.", func(ctx context.Context, in docsSearchInput) (docsSearchResult, error) {
		v, err := index.search(ctx, in)
		v.Version = edition
		return v, err
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
	mcp.AddTool(srv, "forest_docs_read", "Read local Forest guide Markdown by exact slug. Continue with next_offset if present. Examples are reference material and never executed.", func(ctx context.Context, in docsReadInput) (docsPage, error) {
		v, err := index.read(ctx, in)
		v.Version = edition
		return v, err
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
	return nil
}

var guideFilename = regexp.MustCompile(`^[0-9]+-([a-z0-9]+(?:-[a-z0-9]+)*)\.md$`)

func loadGuides(dir string) (guideIndex, error) {
	if dir == "" {
		return nil, errors.New("provide a trusted Forest docs/content directory")
	}
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, errors.New("--docs-dir must be an existing directory without symlinks")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errors.New("cannot open --docs-dir")
	}
	defer root.Close()

	index := guideIndex{}
	const maxGuideBytes = 256 << 10
	budget := 16 << 20
	remaining := 4096
	load := func(folder string) error {
		d, err := root.Open(folder)
		if err != nil {
			return errors.New("cannot open guide directory")
		}
		defer d.Close()
		entries, err := d.ReadDir(remaining + 1)
		if err != nil && !errors.Is(err, io.EOF) {
			return errors.New("cannot list guides")
		}
		remaining -= len(entries)
		if remaining < 0 {
			return errors.New("too many entries under --docs-dir")
		}
		for _, entry := range entries {
			parts := guideFilename.FindStringSubmatch(entry.Name())
			if parts == nil {
				continue
			}
			rel := filepath.Join(folder, entry.Name())
			if !regularPath(root, rel) {
				continue
			}
			if details, err := entry.Info(); err != nil || details.Size() > maxGuideBytes {
				continue
			}
			file, err := root.Open(rel)
			if err != nil {
				return errors.New("cannot open guide")
			}
			data, err := io.ReadAll(io.LimitReader(file, maxGuideBytes+1))
			file.Close()
			if err != nil {
				return errors.New("cannot read guide")
			}
			if len(data) > maxGuideBytes || !utf8.Valid(data) || !bytes.HasPrefix(data, []byte("# ")) || bytes.IndexByte(data, 0) >= 0 {
				continue
			}
			budget -= len(data)
			if budget < 0 {
				return errors.New("guide index exceeds 16 MiB")
			}
			text := string(data)
			title, _, _ := strings.Cut(text, "\n")
			title = strings.TrimSpace(strings.TrimPrefix(title, "# "))
			if title == "" || utf8.RuneCountInString(title) > 256 {
				continue
			}
			slug := filepath.ToSlash(filepath.Join(folder, parts[1]))
			if _, exists := index[slug]; exists {
				return errors.New("duplicate Forest guide slug")
			}
			index[slug] = guide{title: title, text: text, headline: strings.ToLower(title) + " " + strings.ReplaceAll(parts[1], "-", " "), body: strings.ToLower(text)}
		}
		return nil
	}
	if err := load("."); err != nil {
		return nil, err
	}
	if len(index) == 0 {
		return nil, errors.New("no numbered Forest guides found in --docs-dir")
	}
	// Only a numbered top-level guide can introduce a chapter directory.
	parents := make([]string, 0, len(index))
	for slug := range index {
		parents = append(parents, slug)
	}
	for _, slug := range parents {
		info, err := root.Lstat(slug)
		if err == nil && info.IsDir() {
			if err := load(slug); err != nil {
				return nil, err
			}
		}
	}
	return index, nil
}

func (index guideIndex) read(ctx context.Context, in docsReadInput) (docsPage, error) {
	if err := ctx.Err(); err != nil {
		return docsPage{}, err
	}
	g, ok := index[in.Slug]
	if !ok {
		return docsPage{}, errors.New("unknown guide slug, use forest_docs_search first")
	}
	if in.Limit == 0 {
		in.Limit = 8000
	}
	if in.Limit < 1 || in.Limit > 20000 {
		return docsPage{}, errors.New("limit must be between 1 and 20000 characters")
	}
	r := []rune(g.text)
	if in.Offset < 0 || in.Offset >= len(r) {
		return docsPage{}, errors.New("offset outside guide")
	}
	end := min(in.Offset+in.Limit, len(r))
	result := docsPage{Slug: in.Slug, Title: g.title, Text: string(r[in.Offset:end]), Offset: in.Offset, Total: len(r)}
	if end < len(r) {
		result.NextOffset = end
	}
	return result, nil
}

func (index guideIndex) search(ctx context.Context, in docsSearchInput) (docsSearchResult, error) {
	result := docsSearchResult{Results: []docsHit{}}
	if in.Limit == 0 {
		in.Limit = 5
	}
	if in.Limit < 1 || in.Limit > 20 {
		return result, errors.New("limit must be between 1 and 20 guides")
	}
	if utf8.RuneCountInString(in.Query) > 256 {
		return result, errors.New("query exceeds 256 characters")
	}
	query := strings.ToLower(strings.TrimSpace(in.Query))
	terms := strings.FieldsFunc(query, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	if len(terms) == 0 {
		return result, errors.New("enter a topic or symbol")
	}
	slices.Sort(terms)
	terms = slices.Compact(terms)
	if len(terms) > 24 {
		return result, errors.New("use up to 24 distinct search terms")
	}
	// A question like "how do I deploy?" should not match every guide
	// containing the letter "i". Still match the literal phrase below.
	terms = slices.DeleteFunc(terms, func(term string) bool {
		switch term {
		case "a", "an", "and", "do", "does", "for", "how", "i", "in", "is", "the", "to", "what", "with":
			return true
		}
		return false
	})
	words := strings.Fields(query)
	type match struct {
		slug          string
		score, offset int
	}
	var hits []match
	for slug, g := range index {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		// Prefer an exact slug or phrase. Adjacent words help find example
		// commands with positional arguments omitted from the query.
		m := match{slug: slug, offset: -1}
		if slug == query {
			m.score += 10000
		}
		if strings.Contains(g.headline, query) {
			m.score += 500
		}
		if pos := strings.Index(g.body, query); pos >= 0 {
			m.score += 200 + min(12, strings.Count(g.body, query))*5
			next, _ := utf8.DecodeRuneInString(g.body[pos+len(query):])
			if !unicode.IsLetter(next) && !unicode.IsDigit(next) {
				m.score += 25 // mcp.AddTool before mcp.AddToolWithContext
			}
			m.offset = pos
		} else if len(words) >= 3 && len(words) <= 12 {
			for i := 1; i < len(words); i++ {
				if !slices.Contains(terms, words[i-1]) && !slices.Contains(terms, words[i]) {
					continue
				}
				if pos := strings.Index(g.body, words[i-1]+" "+words[i]); pos >= 0 {
					m.score += 90
					m.offset = pos
				}
			}
		}
		for _, term := range terms {
			if strings.Contains(g.headline, term) {
				m.score += 50
			}
			if strings.Contains(slug, term) {
				m.score += 10
			}
			if pos := strings.Index(g.body, term); pos >= 0 {
				m.score += 25
				if m.offset < 0 {
					m.offset = pos
				}
			}
		}
		if m.score > 0 {
			hits = append(hits, m)
		}
	}
	slices.SortFunc(hits, func(a, b match) int {
		if a.score != b.score {
			return b.score - a.score
		}
		if a.offset != b.offset {
			return a.offset - b.offset
		}
		return strings.Compare(a.slug, b.slug)
	})
	for _, m := range hits[:min(len(hits), in.Limit)] {
		g := index[m.slug]
		pos := utf8.RuneCountInString(g.body[:max(m.offset, 0)])
		r := []rune(g.text)
		start := max(0, pos-64)
		snippet := strings.Join(strings.Fields(string(r[start:min(len(r), start+320)])), " ")
		result.Results = append(result.Results, docsHit{Slug: m.slug, Title: g.title, Excerpt: snippet, Offset: start})
	}
	return result, nil
}
