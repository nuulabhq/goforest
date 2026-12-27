//go:build ignore

// Generate the site from this checkout and the documentation shipped in local release tags.
// Run from docs/ with go run ./scripts/catalog.go.
package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/internal/apicatalog"
	"github.com/nuulabhq/goforest/internal/plugincatalog"
	"github.com/nuulabhq/goforest/plugin/registry"
)

const module = apicatalog.Module
const output = ".cache/manual"

type record = map[string]any
type source map[string][]byte

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func write(name string, value any) { writeJSON(filepath.Join(output, name+".json"), value) }
func writeJSON(file string, value any) {
	data, err := json.Marshal(value)
	check(err)
	check(os.MkdirAll(filepath.Dir(file), 0755))
	check(os.WriteFile(file, data, 0644))
}
func current() source {
	files := source{}
	check(filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != ".." && (strings.HasPrefix(d.Name(), ".") || slices.Contains([]string{"reference", "vendor", "node_modules", "testdata", "internal", "cmd"}, d.Name())) {
				return fs.SkipDir
			}
			return nil
		}
		name := filepath.ToSlash(strings.TrimPrefix(p, "../"))
		guide := strings.HasPrefix(name, "docs/content/") && strings.HasSuffix(p, ".md")
		if !guide && (strings.HasPrefix(name, "docs/") || !strings.HasSuffix(p, ".go")) {
			return nil
		}
		files[name], err = os.ReadFile(p)
		return err
	}))
	return files
}
func archived(commit string) source {
	data, err := exec.Command("git", "-C", "..", "archive", commit, "--", "*.go", "docs/*.md").Output()
	check(err)
	tr := tar.NewReader(bytes.NewReader(data))
	files := source{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		check(err)
		if h.Typeflag != tar.TypeReg {
			continue
		}
		files[h.Name], err = io.ReadAll(tr)
		check(err)
	}
	return files
}
func sorted[T any](m map[string]T) []string {
	keys := []string{}
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
func parse(set *token.FileSet, path string, data []byte) *ast.File {
	file, err := parser.ParseFile(set, path, data, parser.ParseComments|parser.SkipObjectResolution)
	check(err)
	return file
}

func build(tag string, src source, packages []apicatalog.Package) record {
	guides := []string{}
	legacyGuide := regexp.MustCompile(`^docs/[0-9]+-[^/]+\.md$`)
	for _, p := range sorted(src) {
		if tag != "checkout" && (legacyGuide.MatchString(p) || strings.HasPrefix(p, "docs/content/") && strings.HasSuffix(p, ".md")) {
			file := strings.TrimPrefix(strings.TrimPrefix(p, "docs/"), "content/")
			guides = append(guides, file)
			write(tag+"/guides/"+file, string(src[p]))
		}
	}
	index := []apicatalog.Metadata{}
	lookup := map[string][]string{}
	count := 0
	for _, pkg := range packages {
		key := pkg.Meta.Key
		for _, s := range pkg.Symbols {
			lookup[key] = append(lookup[key], s.ID)
		}
		count += len(pkg.Symbols)
		index = append(index, pkg.Meta)
		write(tag+"/packages/"+key, pkg)
	}
	write(tag+"/index", index)
	write(tag+"/lookup", lookup)
	fmt.Printf("%s · %d packages · %d symbols\n", tag, len(index), count)
	return record{"version": tag, "packages": len(index), "symbols": count, "guides": guides}
}

func examples(src source) {
	table, err := os.ReadFile("content/14-examples.md")
	check(err)
	pattern := regexp.MustCompile("`examples/([a-z_0-9]+)` \\| \\*\\*([^*]+)\\*\\* \\| ([^|]+) \\|")
	names := pattern.FindAllStringSubmatch(string(table), -1)
	index := []record{}
	for _, row := range names {
		key := row[1]
		set := token.NewFileSet()
		files := []record{}
		cases := []apicatalog.Test{}
		imports := map[string]bool{}
		for _, p := range sorted(src) {
			if !strings.HasPrefix(p, "examples/"+key+"/") {
				continue
			}
			f := parse(set, p, src[p])
			for _, im := range f.Imports {
				path := strings.Trim(im.Path.Value, "\"")
				if path == module {
					imports["forest"] = true
				} else if strings.HasPrefix(path, module+"/") && !strings.HasPrefix(path, module+"/examples/") {
					imports[strings.TrimPrefix(path, module+"/")] = true
				}
			}
			if strings.HasSuffix(p, "_test.go") {
				cases = append(cases, apicatalog.Tests(set, f)...)
			}
			files = append(files, record{"name": strings.TrimPrefix(p, "examples/"+key+"/"), "code": string(src[p])})
		}
		if len(cases) == 0 {
			panic("Missing example tests for " + key)
		}
		item := record{"key": key, "title": row[2], "description": row[3], "packages": sorted(imports), "count": len(cases)}
		index = append(index, item)
		write("examples/"+key, record{"meta": item, "files": files, "tests": cases})
	}
	if len(index) == 0 {
		panic("No applications in the example guide")
	}
	write("examples/index", index)
}

// A working tree can include unpublished declarations. Its fingerprint
// identifies the actual catalog inputs. Only link to GitHub for files that
// still match the commit, including their line numbers.
func checkoutMetadata(next record, src source) {
	digest := sha256.New()
	for _, name := range sorted(src) {
		fmt.Fprintf(digest, "%s\x00%d\x00", name, len(src[name]))
		digest.Write(src[name])
	}
	next["revision"] = fmt.Sprintf("sha256:%x", digest.Sum(nil))
	head, err := exec.Command("git", "-C", "..", "rev-parse", "--verify", "HEAD").Output()
	if err != nil {
		return
	}
	commit := strings.TrimSpace(string(head))
	files, err := exec.Command("git", "-C", "..", "ls-tree", "-r", "--name-only", "-z", commit).Output()
	check(err)
	tracked := map[string]bool{}
	for _, file := range strings.Split(string(files), "\x00") {
		tracked[file] = true
	}
	changes, err := exec.Command("git", "-C", "..", "diff", "--no-renames", "--name-only", "-z", commit, "--", "*.go", "docs/content/*.md").Output()
	check(err)
	for _, file := range strings.Split(string(changes), "\x00") {
		delete(tracked, file)
	}
	local := []string{}
	for _, file := range sorted(src) {
		if !tracked[file] {
			local = append(local, file)
		}
	}
	next["commit"], next["localFiles"] = commit, local
	if len(local) == 0 && len(changes) == 0 {
		next["revision"] = commit
	}
}

// Rebuild the static directory from the CLI's exact source bundles. Only
// reviewed examples enter the docs. User projects and env files stay outside.
func pluginDirectory() {
	bundles, err := plugincatalog.Bundles()
	check(err)
	const dir = ".cache/plugin-registry"
	check(os.RemoveAll(dir))
	for _, b := range bundles {
		_, err = registry.Publish(dir, b)
		check(err)
	}
}

func main() {
	pluginDirectory()
	src := current()
	packages, err := apicatalog.Build(src)
	check(err)
	next := build("checkout", src, packages)
	checkoutMetadata(next, src)
	versions := []record{next}
	examples(src)
	tags, err := exec.Command("git", "tag", "--sort=-version:refname", "--merged", "HEAD").Output()
	if err == nil {
		valid := regexp.MustCompile("^v[0-9]+\\.[0-9]+\\.[0-9]+$")
		for _, tag := range strings.Fields(string(tags)) {
			if !valid.MatchString(tag) {
				continue
			}
			ref, err := exec.Command("git", "-C", "..", "rev-parse", "--verify", "refs/tags/"+tag+"^{commit}").Output()
			check(err)
			commit := strings.TrimSpace(string(ref))
			files := archived(commit)
			packages, err := apicatalog.Build(files)
			check(err)
			// Publish the very same declarations to the site and CLI.
			writeJSON(filepath.Join(".cache", "forest-api", tag+".json"), apicatalog.Release{Version: tag, Packages: packages})
			release := build(tag, files, packages)
			release["revision"], release["commit"] = commit, commit
			versions = append(versions, release)
		}
	}
	write("versions", versions)
}
