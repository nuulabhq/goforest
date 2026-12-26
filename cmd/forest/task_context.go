package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Only source coordinates and declaration names are returned. Task text,
// comments, literals, raw code and parse diagnostics never leave this scan.
type taskMatch struct {
	File    string   `json:"file"`
	Line    int      `json:"line"`
	End     int      `json:"end"`
	Symbol  string   `json:"symbol"`
	Role    string   `json:"role"`
	Signals []string `json:"signals,omitempty"`
	score   int
}

var wordParts = regexp.MustCompile(`[A-Z]+[a-z]*|[a-z]+|[0-9]+`)

func taskWords(query string) ([]string, error) {
	if len(query) > 512 || !utf8.ValidString(query) || strings.IndexFunc(query, unicode.IsControl) >= 0 {
		return nil, errors.New("use a single task of up to 512 bytes")
	}
	var words []string
	for _, w := range wordParts.FindAllString(query, -1) {
		w = strings.ToLower(w)
		switch w {
		case "i", "an", "the", "to", "and", "with", "it", "of", "a", "in", "for", "on", "is", "add", "create", "use", "fix", "implement", "support", "build", "new", "change", "update", "please", "my", "this", "by", "go", "forest":
			continue
		}
		w = strings.TrimSuffix(w, "s")
		switch w {
		case "paginated", "paginate", "pagination", "paging", "page":
			w = "pag"
		case "escalate", "escalation":
			w = "escalat"
		case "validation", "validate":
			w = "validat"
		case "authorize", "authorization", "authentication":
			w = "auth"
		}
		if len(w) >= 2 && !slices.Contains(words, w) {
			words = append(words, w)
		}
	}
	if len(words) == 0 || len(words) > 24 {
		return nil, errors.New("describe a specific task using 1 to 24 keywords")
	}
	return words, nil
}
func matchTerms(v string, words []string) int {
	v = strings.ToLower(v)
	n := 0
	for _, w := range words {
		if strings.Contains(v, w) {
			n++
		}
	}
	return n
}

var taskSignals = []struct {
	key     string
	markers []string
}{
	{"auth", []string{"auth", "guard", "principal", "session", "member", "permission", "forbidden", "unauthorized"}},
	{"tenant", []string{"tenant", "workspace"}},
	{"pagination", []string{"paginat", "page", "limit", "offset", "cursor"}},
	{"transaction", []string{"transaction", "begintx", "commit", "rollback", "lock"}},
	{"validation", []string{"validat", "strictjson", "decode", "badrequest"}},
	{"idempotency", []string{"idempoten"}},
}

func taskDeclaration(fs *token.FileSet, name string, d ast.Decl, words []string) (taskMatch, bool) {
	m := taskMatch{File: name, Line: fs.PositionFor(d.Pos(), false).Line, End: fs.PositionFor(d.End(), false).Line}
	switch decl := d.(type) {
	case *ast.FuncDecl:
		m.Symbol = decl.Name.Name
		m.Role = "function"
		if decl.Recv != nil {
			m.Role = "method"
		}
		if strings.HasSuffix(name, "_test.go") {
			if !strings.HasPrefix(m.Symbol, "Test") && !strings.HasPrefix(m.Symbol, "Example") && !strings.HasPrefix(m.Symbol, "Fuzz") {
				return m, false
			}
			m.Role = "test"
		}
	case *ast.GenDecl:
		if decl.Tok != token.TYPE || len(decl.Specs) != 1 {
			return m, false
		}
		m.Symbol = decl.Specs[0].(*ast.TypeSpec).Name.Name
		m.Role = "type"
	default:
		return m, false
	}
	if len(m.Symbol) > 100 || !token.IsIdentifier(m.Symbol) {
		return m, false
	}
	m.score = 9*matchTerms(m.Symbol, words) + 4*matchTerms(name, words)
	used := make(map[string]bool)
	signal := make([]bool, len(taskSignals))
	ast.Inspect(d, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Ident:
			id := strings.ToLower(v.Name)
			for _, w := range words {
				if strings.Contains(id, w) {
					used[w] = true
				}
			}
			for i, s := range taskSignals {
				if !signal[i] && matchTerms(id, s.markers) > 0 {
					signal[i] = true
				}
			}
		case *ast.CallExpr:
			if sel, ok := v.Fun.(*ast.SelectorExpr); ok && m.Role != "test" && len(v.Args) > 0 {
				switch sel.Sel.Name {
				case "GET", "POST", "PUT", "PATCH", "DELETE", "Resource", "TenantResource", "HandleFunc":
					m.Role = "routes"
					for _, arg := range v.Args {
						if literal, ok := doctorLiteral(arg); ok && matchTerms(literal, words) > 0 {
							m.score += 5
							break
						}
					}
				}
			}
		}
		return true
	})
	m.score += 3 * len(used)
	for i, found := range signal {
		if found {
			m.Signals = append(m.Signals, taskSignals[i].key)
		}
	}
	return m, m.score > 0
}

func (p *projectContext) focus(ctx context.Context, dir, query string) error {
	return p.focusPage(ctx, dir, query, "", "")
}

func (p *projectContext) partial(reason string) {
	p.Truncated = true
	if !slices.Contains(p.Partial, reason) {
		p.Partial = append(p.Partial, reason)
	}
}

type taskPage struct {
	key                 string
	start, offset, next int
}

// Use a single representation for each matched declaration, so cursor
// offsets stay interchangeable between full and brief pages.
func (p *projectContext) formatTask(brief bool) int {
	if !brief {
		return 500
	}
	for _, m := range p.Matches {
		p.Locations = append(p.Locations, fmt.Sprintf("%s:%d-%d %s", m.File, m.Line, m.End, m.Symbol))
	}
	p.Matches, p.Features, p.Modules, p.Files, p.Commands = nil, nil, nil, nil, nil
	return 180
}

// Each scan returns ranked declarations in pages. Finish the current set of
// matches before advancing to the first entry of the next scan.
func (p *projectContext) taskCursor() {
	page := p.taskPage
	if page == nil {
		return
	}
	p.NextCursor = ""
	count := len(p.Matches) + len(p.Locations)
	if page.offset+count < p.MatchCount {
		if count > 0 {
			p.NextCursor = fmt.Sprintf("%s:%d:%d", page.key, page.start, page.offset+count)
		}
	} else if page.next > 0 {
		p.NextCursor = fmt.Sprintf("%s:%d:0", page.key, page.next)
	}
}
func taskDirectory(name string) bool {
	return validDirectory(name) && !slices.Contains([]string{"vendor", "node_modules", "reference", "testdata", "dist", "bin", "build"}, name)
}

// A package selected by an agent must be inside this module. Check every
// component before using the path for inspection or trusted MCP test runs.
func validatePackageScope(root *os.Root, scope string) error {
	if !fs.ValidPath(scope) || len(scope) > 320 {
		return errors.New("invalid package scope")
	}
	if scope != "." {
		folder := "."
		for _, name := range strings.Split(scope, "/") {
			folder = path.Join(folder, name)
			if !taskDirectory(name) {
				return errors.New("invalid package scope")
			}
			info, err := root.Lstat(folder)
			if err != nil || !info.IsDir() {
				return errors.New("scope must be a project directory without symlinks")
			}
			if _, err := root.Lstat(folder + "/go.mod"); !os.IsNotExist(err) {
				return errors.New("select the nested module root instead")
			}
		}
	}
	return nil
}

func (p *projectContext) focusPage(ctx context.Context, dir, query, scope, cursor string) error {
	words, err := taskWords(query)
	if err != nil {
		return err
	}
	if scope == "" {
		scope = "."
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.New("cannot inspect project")
	}
	defer root.Close()
	if err := validatePackageScope(root, scope); err != nil {
		return err
	}
	// A cursor is a bounded traversal position, never a user-controlled path.
	// The key catches accidental reuse for a different query or subtree.
	const maxEntries = 65536
	page := &taskPage{key: fmt.Sprintf("%.8x", sha256.Sum256([]byte(query+"\x00"+scope)))}
	if cursor != "" {
		parts := strings.SplitN(cursor, ":", 3)
		if len(parts) != 3 || len(cursor) > 40 || parts[0] != page.key {
			return errors.New("invalid task cursor")
		}
		start, e1 := strconv.Atoi(parts[1])
		offset, e2 := strconv.Atoi(parts[2])
		if e1 != nil || e2 != nil || start < 0 || start >= maxEntries || offset < 0 || offset > 1<<20 || start == 0 && offset == 0 {
			return errors.New("invalid task cursor")
		}
		page.start, page.offset = start, offset
	}
	p.taskPage = page
	if p.Truncated {
		p.partial("project_summary")
	}
	var matches []taskMatch
	files, left, visited := 0, 8<<20, 0
	remainingEntries := maxEntries
	fset := token.NewFileSet()
	var scan func(string) error
	scan = func(folder string) error {
		if remainingEntries == 0 {
			p.partial("scope_required")
			return nil
		}
		if len(folder) > 320 {
			p.partial("path_length")
			return nil
		}
		f, err := root.Open(folder)
		if err != nil {
			p.partial("directory_read")
			return nil
		}
		// Skip already visited entries without parsing their source. Bound
		// metadata work even when the caller supplies a very large offset.
		items, readErr := f.ReadDir(remainingEntries + 1)
		if len(items) > remainingEntries {
			items = items[:remainingEntries]
			p.partial("scope_required")
		}
		remainingEntries -= len(items)
		f.Close()
		if readErr != nil && readErr != io.EOF {
			p.partial("directory_read")
			return nil
		}
		type item struct {
			os.DirEntry
			priority int
		}
		ordered := make([]item, len(items))
		for i, e := range items {
			ordered[i] = item{e, matchTerms(e.Name(), words)}
		}
		slices.SortFunc(ordered, func(a, b item) int {
			if n := cmp.Compare(b.priority, a.priority); n != 0 {
				return n
			}
			return cmp.Compare(a.Name(), b.Name())
		})
		for _, e := range ordered {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if visited >= maxEntries {
				p.partial("scope_required")
				return fs.SkipAll
			}
			if visited-page.start >= 4096 {
				page.next = visited
				p.partial("entries")
				return fs.SkipAll
			}
			visited++
			name := e.Name()
			rel := path.Join(folder, name)
			if e.IsDir() {
				if !taskDirectory(name) {
					continue
				}
				if _, err := root.Lstat(rel + "/go.mod"); !os.IsNotExist(err) {
					continue
				}
				if err := scan(rel); err != nil {
					return err
				}
				continue
			}
			if visited <= page.start || !doctorFilename.MatchString(name) || !regularPath(root, rel) {
				continue
			}
			if files >= 512 {
				page.next = visited - 1
				p.partial("files")
				return fs.SkipAll
			}
			src := p.source(root, rel)
			files++
			if src == nil {
				p.partial("source_unavailable")
				continue
			}
			if len(src) > left {
				page.next = visited - 1
				p.partial("bytes")
				return fs.SkipAll
			}
			left -= len(src)
			file, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
			if err != nil {
				p.partial("parse")
				continue
			}
			for _, decl := range file.Decls {
				if m, ok := taskDeclaration(fset, rel, decl, words); ok {
					matches = append(matches, m)
				}
			}
		}
		return nil
	}
	if err := scan(scope); err != nil && err != fs.SkipAll {
		return err
	}
	slices.SortStableFunc(matches, func(a, b taskMatch) int { return cmp.Compare(b.score, a.score) })
	// Put one representative per role first without removing any matches.
	roles := map[string]bool{}
	ordered := make([]taskMatch, 0, len(matches))
	var rest []taskMatch
	for _, m := range matches {
		if roles[m.Role] {
			rest = append(rest, m)
			continue
		}
		roles[m.Role] = true
		ordered = append(ordered, m)
	}
	ordered = append(ordered, rest...)
	p.MatchCount = len(ordered)
	if page.offset > 0 && page.offset >= len(ordered) || page.start > 0 && page.start >= visited {
		return errors.New("stale task cursor, restart search")
	}
	p.Matches = slices.Clone(ordered[page.offset:min(page.offset+12, len(ordered))])
	if page.offset+len(p.Matches) < len(ordered) {
		p.partial("matches")
	}
	p.taskCursor()
	p.Modules = []string{}
	p.InternalPackages = nil
	p.Features = []string{}
	p.Files = []string{}
	p.Commands = []string{"forest test --agent"}
	return nil
}
