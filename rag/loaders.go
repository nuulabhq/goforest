package rag

import (
	"encoding/csv"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/net/html"
)

// FileLoader reads local files matching glob patterns into rag.Documents with
// source path, extension, and format-aware text extraction (plain text, Markdown,
// HTML, and CSV).
type FileLoader struct {
	// Root optionally restricts loading and produces relative Document IDs.
	Root string
	// MaxBytes caps per-file size (default 10 MiB).
	MaxBytes int64
}

// LoadGlob loads all files matching pattern (supports standard filepath.Glob
// patterns as well as "**" recursive directory globs).
func (l FileLoader) LoadGlob(pattern string) ([]Document, error) {
	if strings.TrimSpace(pattern) == "" {
		return nil, errors.New("rag: glob pattern is required")
	}
	maxBytes := l.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}

	var paths []string
	if strings.Contains(pattern, "**") {
		root := l.Root
		if root == "" {
			root = "."
		}
		prefix, suffix, _ := strings.Cut(pattern, "**")
		baseDir := filepath.Join(root, strings.TrimSuffix(prefix, string(filepath.Separator)))
		suffix = strings.TrimPrefix(suffix, "/")
		suffix = strings.TrimPrefix(suffix, string(filepath.Separator))
		err := filepath.WalkDir(baseDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if suffix == "" {
				paths = append(paths, p)
				return nil
			}
			matched, merr := filepath.Match(suffix, filepath.Base(p))
			if merr != nil {
				return merr
			}
			if matched {
				paths = append(paths, p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	} else {
		p := pattern
		if l.Root != "" && !filepath.IsAbs(p) {
			p = filepath.Join(l.Root, p)
		}
		var err error
		paths, err = filepath.Glob(p)
		if err != nil {
			return nil, err
		}
	}

	docs := make([]Document, 0, len(paths))
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || info.Size() > maxBytes {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		ext := strings.ToLower(filepath.Ext(p))
		text := extractTextByExt(ext, raw)
		if strings.TrimSpace(text) == "" {
			continue
		}
		id := filepath.ToSlash(p)
		if l.Root != "" {
			if rel, err := filepath.Rel(l.Root, p); err == nil {
				id = filepath.ToSlash(rel)
			}
		}
		docs = append(docs, Document{
			ID:   id,
			Text: text,
			Metadata: map[string]string{
				"source": id,
				"ext":    ext,
			},
		})
	}
	return docs, nil
}

func extractTextByExt(ext string, raw []byte) string {
	switch ext {
	case ".html", ".htm":
		return extractHTMLText(string(raw))
	case ".csv":
		return extractCSVText(string(raw))
	default:
		return string(raw)
	}
}

func extractHTMLText(src string) string {
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return src
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style" || n.Data == "noscript") {
			return
		}
		if n.Type == html.TextNode {
			if t := strings.TrimSpace(n.Data); t != "" {
				if b.Len() > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(t)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return b.String()
}

func extractCSVText(src string) string {
	r := csv.NewReader(strings.NewReader(src))
	rows, err := r.ReadAll()
	if err != nil || len(rows) == 0 {
		return src
	}
	headers := rows[0]
	var lines []string
	for _, row := range rows[1:] {
		parts := make([]string, 0, len(row))
		for i, cell := range row {
			col := ""
			if i < len(headers) {
				col = strings.TrimSpace(headers[i])
			}
			if col != "" {
				parts = append(parts, col+": "+strings.TrimSpace(cell))
			} else {
				parts = append(parts, strings.TrimSpace(cell))
			}
		}
		lines = append(lines, strings.Join(parts, ", "))
	}
	if len(lines) == 0 {
		return strings.Join(headers, ", ")
	}
	return strings.Join(lines, "\n")
}

// Chunker splits a Document into Hits with accurate zero-based rune offsets.
type Chunker func(doc Document, size, overlap int) []Hit

// RecursiveChunk splits text along natural boundaries (paragraphs, headings,
// lines, sentences, words) before falling back to rune boundaries, preserving
// accurate zero-based rune offsets.
func RecursiveChunk(doc Document, size, overlap int) []Hit {
	if size <= 0 || overlap < 0 || overlap >= size || doc.Text == "" {
		return nil
	}
	runes := []rune(doc.Text)
	n := len(runes)
	var hits []Hit
	start := 0
	for start < n {
		end := min(start+size, n)
		if end < n {
			if cut := findSplitPoint(runes, start, end); cut > start {
				end = cut
			}
		}
		hits = append(hits, Hit{
			Document: Document{
				ID:       doc.ID,
				Text:     string(runes[start:end]),
				Metadata: cloneMeta(doc.Metadata),
			},
			Start: start,
			End:   end,
		})
		if end >= n {
			break
		}
		next := end - overlap
		if next <= start {
			next = end
		}
		start = next
	}
	return hits
}

func findSplitPoint(runes []rune, start, limit int) int {
	minCut := start + (limit-start)/2
	// Prefer paragraph breaks ("\n\n"), then newlines, then sentence ends, then spaces.
	for i := limit - 1; i > minCut; i-- {
		if runes[i] == '\n' && i > start && runes[i-1] == '\n' {
			return i + 1
		}
	}
	for i := limit - 1; i > minCut; i-- {
		if runes[i] == '\n' {
			return i + 1
		}
	}
	for i := limit - 1; i > minCut; i-- {
		if (runes[i] == '.' || runes[i] == '!' || runes[i] == '?') && i+1 < limit && runes[i+1] == ' ' {
			return i + 2
		}
	}
	for i := limit - 1; i > minCut; i-- {
		if runes[i] == ' ' || runes[i] == '\t' {
			return i + 1
		}
	}
	return limit
}

// MarkdownChunk splits a Markdown document by ATX headings (# / ## / ###) first,
// annotating each chunk's metadata["heading"], then recursively chunks oversized sections.
func MarkdownChunk(doc Document, size, overlap int) []Hit {
	if size <= 0 || overlap < 0 || overlap >= size || doc.Text == "" {
		return nil
	}
	lines := strings.SplitAfter(doc.Text, "\n")
	type section struct {
		heading string
		start   int
		text    string
	}
	var sections []section
	var cur strings.Builder
	curHeading := ""
	curStart := 0
	runeOffset := 0

	flush := func() {
		if cur.Len() > 0 {
			sections = append(sections, section{heading: curHeading, start: curStart, text: cur.String()})
			cur.Reset()
		}
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			flush()
			curHeading = strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			curStart = runeOffset
		}
		cur.WriteString(line)
		runeOffset += len([]rune(line))
	}
	flush()

	var out []Hit
	for _, sec := range sections {
		meta := cloneMeta(doc.Metadata)
		if sec.heading != "" {
			if meta == nil {
				meta = map[string]string{}
			}
			meta["heading"] = sec.heading
		}
		sub := RecursiveChunk(Document{ID: doc.ID, Text: sec.text, Metadata: meta}, size, overlap)
		for _, h := range sub {
			h.Start += sec.start
			h.End += sec.start
			out = append(out, h)
		}
	}
	return out
}

func cloneMeta(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
