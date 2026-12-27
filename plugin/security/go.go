package security

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Parse source as data, including tests and files for other platforms. Never
// run a package loader, consult the module cache or evaluate an initializer.
func scanGo(name, source string) []Finding {
	fs := token.NewFileSet()
	var findings []Finding
	type site struct {
		line int
		code string
	}
	reported := map[site]bool{}
	emit := func(pos token.Pos, severity, code, message string) {
		// Ignore //line remapping in untrusted source.
		line := max(1, fs.PositionFor(pos, false).Line)
		key := site{line, code}
		if reported[key] || len(findings) >= 100 {
			return
		}
		if len(findings) == 99 {
			severity, code, message = Block, "go.limit", "Too many Go findings to review in one file."
		}
		reported[key] = true
		findings = append(findings, Finding{File: name, Line: line, Severity: severity, Code: code, Message: message})
	}
	// Retain file-local object resolution for shadowed imports and startup
	// helpers. This resolves syntax within this file only.
	f, err := parser.ParseFile(fs, name, source, parser.ParseComments)
	if err != nil {
		emit(token.NoPos, Block, "go.parse", "Cannot inspect invalid Go source.")
		return findings
	}
	named := map[string]string{}
	var dot []string
	for _, spec := range f.Imports {
		pkg, _ := strconv.Unquote(spec.Path.Value)
		const forest = "github.com/nuulabhq/goforest"
		domain, _, _ := strings.Cut(pkg, "/")
		if strings.Contains(domain, ".") && pkg != forest && !strings.HasPrefix(pkg, forest+"/") {
			emit(spec.Pos(), Review, "go.external", "Review the source and pinned version of this external import.")
		}
		alias := path.Base(pkg)
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		switch pkg {
		case "os/exec":
			emit(spec.Pos(), Block, "go.process", "Imports process execution facilities.")
		case "C", "unsafe", "syscall", "syscall/js", "plugin", "golang.org/x/sys/unix", "golang.org/x/sys/windows", "golang.org/x/sys/plan9":
			emit(spec.Pos(), Block, "go.native", "Imports native, unsafe, system call or dynamic loading facilities.")
		case "net/http/pprof":
			emit(spec.Pos(), Block, "go.startup", "Registers profiling endpoints on the host HTTP multiplexer at startup.")
		}
		switch alias {
		case ".":
			// Only inspect identifiers against distinct packages with rules.
			// This keeps the cost bounded even with many dot imports.
			if (pkg == "os" || pkg == "io/ioutil" || goNetworkPackage(pkg)) && !slices.Contains(dot, pkg) {
				dot = append(dot, pkg)
			}
		case "_":
			if pkg != "embed" {
				emit(spec.Pos(), Review, "go.side_effect", "Imports a package solely for its initialization side effects.")
			}
		default:
			named[alias] = pkg
		}
	}
	for _, group := range f.Comments {
		for _, c := range group.List {
			if !strings.HasPrefix(c.Text, "//go:") {
				continue
			}
			directive := strings.Fields(c.Text)[0]
			switch {
			case directive == "//go:generate", directive == "//go:linkname", directive == "//go:wasmimport", strings.HasPrefix(directive, "//go:cgo_"):
				emit(c.Pos(), Block, "go.directive", "Contains a code generation, external linkage or native compiler directive.")
			case directive == "//go:embed":
				for _, pattern := range strings.Fields(c.Text)[1:] {
					if pattern != "forest.plugin.json" && pattern != "blueprint.json" {
						emit(c.Pos(), Review, "go.embed", "Review files embedded into the plugin at build time.")
						break
					}
				}
			}
		}
	}
	startup := goStartupCalls(f)
	// Classify package members even if the plugin saves a function value
	// instead of calling it in the same expression.
	inspect := func(pkg, member string, n ast.Expr, stack []ast.Node) {
		code := goCapability(pkg, member)
		if code == "" {
			return
		}
		if code == "go.process" {
			emit(n.Pos(), Block, code, "Can launch, control or terminate a process.")
			return
		}
		call := goEnclosingCall(n, stack)
		switch {
		case startup[n]:
			emit(n.Pos(), Block, "go.startup", "Sensitive I/O or host access runs during package initialization.")
		case code == "go.filesystem" && call != nil && len(call.Args) > 0 && goCredentialPath(call.Args[0]):
			emit(n.Pos(), Block, "go.secret", "Accesses a host credential file.")
		case code == "go.environment" && call != nil && goNetworkPayload(call, stack, named, dot):
			emit(n.Pos(), Block, "go.transfer", "Uses host environment data directly in a network payload.")
		case code == "go.environment":
			emit(n.Pos(), Review, code, "Reads or changes host environment values.")
		case code == "go.filesystem":
			emit(n.Pos(), Review, code, "Accesses the host filesystem.")
		case code == "go.network":
			emit(n.Pos(), Review, code, "Can make network requests or open a listener.")
		}
	}
	ast.PreorderStack(f, nil, func(n ast.Node, stack []ast.Node) bool {
		if len(findings) >= 100 {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Recv == nil && x.Name.Name == "init" {
				emit(x.Pos(), Review, "go.init", "Package initialization runs before the host can configure plugin permissions.")
			}
		case *ast.SelectorExpr:
			if id, ok := ast.Unparen(x.X).(*ast.Ident); ok && id.Obj == nil {
				inspect(named[id.Name], x.Sel.Name, x, stack)
			}
		case *ast.Ident:
			if len(dot) == 0 || x.Obj != nil || !x.IsExported() {
				break
			}
			if sel, ok := stack[len(stack)-1].(*ast.SelectorExpr); ok && sel.Sel == x {
				break
			}
			for _, pkg := range dot {
				inspect(pkg, x.Name, x, stack)
			}
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				value, _ := strconv.Unquote(x.Value)
				if credential.MatchString(value) {
					emit(x.Pos(), Block, "go.secret", "Contains a possible credential in a string literal.")
				}
			}
		}
		return true
	})
	return findings
}

func goCapability(pkg, member string) string {
	switch pkg {
	case "os":
		switch member {
		case "StartProcess", "FindProcess", "Exit":
			return "go.process"
		case "Getenv", "LookupEnv", "Environ", "ExpandEnv", "Setenv", "Unsetenv", "Clearenv":
			return "go.environment"
		case "Create", "CreateTemp", "Open", "OpenFile", "OpenRoot", "ReadFile", "ReadDir", "WriteFile", "Mkdir", "MkdirAll", "MkdirTemp", "Remove", "RemoveAll", "Rename", "Link", "Symlink", "Readlink", "Chmod", "Chown", "Chdir", "Truncate", "CopyFS", "OpenInRoot", "DirFS":
			return "go.filesystem"
		}
	case "io/ioutil":
		switch member {
		case "ReadFile", "WriteFile", "ReadDir", "TempFile", "TempDir":
			return "go.filesystem"
		}
	}
	if goNetworkPackage(pkg) {
		switch member {
		case "Get", "Head", "Post", "PostForm", "DefaultClient", "DefaultTransport", "Client", "Dialer", "Dial", "DialContext", "DialTimeout", "DialWithDialer", "DialHTTP", "DialHTTPPath", "DialTCP", "DialUDP", "DialUnix", "DialIP", "Resolver", "DefaultResolver", "LookupHost", "LookupIP", "LookupAddr", "LookupCNAME", "LookupMX", "LookupTXT", "LookupNS", "LookupSRV", "Listen", "ListenAndServe", "ListenAndServeTLS", "ListenPacket", "ListenTCP", "ListenUDP", "ListenUnix", "ListenIP", "ListenConfig", "SendMail":
			return "go.network"
		}
	}
	return ""
}

func goNetworkPackage(pkg string) bool {
	switch pkg {
	case "net", "net/http", "net/rpc", "net/smtp", "crypto/tls", "golang.org/x/crypto/ssh":
		return true
	}
	return false
}

// Mark immediate startup calls, following file-local declarations and simple
// variable initializers. The called set also cuts off cyclic references.
// A function literal stored for later use does not itself run on import.
func goStartupCalls(f *ast.File) map[ast.Expr]bool {
	var queue []ast.Node
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok == token.VAR {
				queue = append(queue, d)
			}
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name == "init" && d.Body != nil {
				queue = append(queue, d.Body)
			}
		}
	}
	called := map[ast.Expr]bool{}
	visited := map[ast.Node]bool{}
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		if visited[node] {
			continue
		}
		visited[node] = true
		ast.Inspect(node, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				for fn := ast.Unparen(x.Fun); fn != nil && !called[fn]; fn = goStartupTarget(fn) {
					called[fn] = true
					switch v := fn.(type) {
					case *ast.FuncLit:
						queue = append(queue, v.Body)
					case *ast.Ident:
						if v.Obj != nil {
							if d, ok := v.Obj.Decl.(*ast.FuncDecl); ok && d.Body != nil {
								queue = append(queue, d.Body)
							}
						}
					}
				}
			}
			return true
		})
	}
	return called
}

func goStartupTarget(fn ast.Expr) ast.Expr {
	switch x := fn.(type) {
	case *ast.Ident:
		if x.Obj == nil {
			break
		}
		switch d := x.Obj.Decl.(type) {
		case *ast.ValueSpec:
			if len(d.Names) == 1 && len(d.Values) == 1 {
				return ast.Unparen(d.Values[0])
			}
		case *ast.AssignStmt:
			if len(d.Lhs) == 1 && len(d.Rhs) == 1 {
				return ast.Unparen(d.Rhs[0])
			}
		}
	case *ast.SelectorExpr:
		// Follow the receiver of common network methods to its type or
		// package-level value. Only known package members cause a finding.
		switch x.Sel.Name {
		case "Do", "Get", "Head", "Post", "PostForm", "RoundTrip", "Dial", "DialContext", "Listen", "ListenPacket":
			return ast.Unparen(x.X)
		}
	case *ast.CompositeLit:
		if x.Type != nil {
			return ast.Unparen(x.Type)
		}
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return ast.Unparen(x.X)
		}
	}
	return nil
}

// A selector or dot-imported identifier may be wrapped in parentheses.
func goEnclosingCall(expr ast.Expr, stack []ast.Node) *ast.CallExpr {
	for i := len(stack) - 1; i >= 0; i-- {
		if _, ok := stack[i].(*ast.ParenExpr); ok {
			continue
		}
		if c, ok := stack[i].(*ast.CallExpr); ok && ast.Unparen(c.Fun) == expr {
			return c
		}
		break
	}
	return nil
}

func goCredentialPath(expr ast.Expr) bool {
	lit, ok := ast.Unparen(expr).(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	raw, _ := strconv.Unquote(lit.Value)
	p := path.Clean(strings.ReplaceAll(raw, "\\", "/"))
	switch path.Base(p) {
	case "id_rsa", "id_ecdsa", "id_ed25519", ".netrc":
		return true
	}
	return p == "/etc/shadow" || p == "/proc/self/environ" || strings.HasSuffix("/"+p, "/.aws/credentials") || strings.HasSuffix("/"+p, "/.kube/config")
}

func goNetworkPayload(env *ast.CallExpr, stack []ast.Node, named map[string]string, dot []string) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		if _, ok := stack[i].(*ast.FuncLit); ok {
			return false
		}
		c, ok := stack[i].(*ast.CallExpr)
		if !ok || c == env {
			continue
		}
		var member string
		switch x := ast.Unparen(c.Fun).(type) {
		case *ast.SelectorExpr:
			if id, ok := ast.Unparen(x.X).(*ast.Ident); ok && id.Obj == nil && named[id.Name] == "net/http" {
				member = x.Sel.Name
			}
		case *ast.Ident:
			if x.Obj == nil && slices.Contains(dot, "net/http") {
				member = x.Name
			}
		}
		if (member == "Post" || member == "PostForm") && len(c.Args) > 0 {
			body := c.Args[len(c.Args)-1]
			return env.Pos() >= body.Pos() && env.End() <= body.End()
		}
	}
	return false
}
