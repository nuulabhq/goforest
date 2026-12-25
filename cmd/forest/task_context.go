package main

import (
	"cmp"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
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
	words, err := taskWords(query)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.New("cannot inspect project")
	}
	defer root.Close()
	var matches []taskMatch
	files, left, entries := 0, 8<<20, 4096
	fs := token.NewFileSet()
	var scan func(string) error
	scan = func(folder string) error {
		if len(folder) > 320 || entries <= 0 || left <= 0 || files >= 512 {
			p.Truncated = true
			return nil
		}
		f, err := root.Open(folder)
		if err != nil {
			p.Truncated = true
			return nil
		}
		items, readErr := f.ReadDir(entries + 1)
		f.Close()
		if readErr != nil && readErr != io.EOF {
			p.Truncated = true
			return nil
		}
		if len(items) > entries {
			items = items[:entries]
			p.Truncated = true
		}
		entries -= len(items)
		slices.SortFunc(items, func(a, b os.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })
		for _, e := range items {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			name := e.Name()
			rel := path.Join(folder, name)
			if e.IsDir() {
				if !validDirectory(name) || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || slices.Contains([]string{"vendor", "node_modules", "reference", "testdata", "dist", "bin", "build"}, name) {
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
			if !doctorFilename.MatchString(name) || !regularPath(root, rel) {
				continue
			}
			if files >= 512 || left <= 0 {
				p.Truncated = true
				return nil
			}
			src := p.source(root, rel)
			files++
			left -= len(src)
			if src == nil || left < 0 {
				p.Truncated = true
				continue
			}
			file, err := parser.ParseFile(fs, rel, src, parser.SkipObjectResolution)
			if err != nil {
				p.Truncated = true
				continue
			}
			for _, decl := range file.Decls {
				if m, ok := taskDeclaration(fs, rel, decl, words); ok {
					matches = append(matches, m)
				}
			}
		}
		return nil
	}
	if err = scan("."); err != nil {
		return err
	}
	slices.SortStableFunc(matches, func(a, b taskMatch) int { return cmp.Compare(b.score, a.score) })
	// Place one representative of each role first so a large controller cannot
	// crowd useful test and service locations out of a short response.
	roles := map[string]bool{}
	for _, m := range matches {
		if !roles[m.Role] {
			roles[m.Role] = true
			p.Matches = append(p.Matches, m)
		}
	}
	for _, m := range matches {
		if len(p.Matches) >= 12 {
			break
		}
		if !slices.ContainsFunc(p.Matches, func(a taskMatch) bool { return a.File == m.File && a.Line == m.Line }) {
			p.Matches = append(p.Matches, m)
		}
	}
	p.MatchCount = len(matches)
	if len(matches) > len(p.Matches) {
		p.Truncated = true
	}
	p.Modules = []string{}
	p.InternalPackages = nil
	p.Features = []string{}
	p.Files = []string{}
	p.Commands = []string{"forest test --agent"}
	return nil
}
