package main

import (
	"encoding/json"
	"errors"
	"go/build"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/internal/apicatalog"
)

type apiEdition struct {
	provenance string
	packages   []apicatalog.Package
}

type apiLibrary map[string]apiEdition

const checkoutAPI = "checkout"

// Match only the declared dependency. A replacement target comes from an
// untrusted manifest and must never be opened or echoed by an agent tool.
func selectAPI(project, requested string) (apiOutput, error) {
	var p projectContext
	if _, err := os.Lstat(filepath.Join(project, "go.mod")); !os.IsNotExist(err) {
		if p, err = inspectProject(project); err != nil {
			return apiOutput{}, err
		}
	}
	out := apiOutput{Module: p.Module, RequiredVersion: p.ForestVersion, Replaced: p.ForestReplaced, Version: requested}
	ambiguous := p.ForestReplaced || apiWorkspace(project)
	switch {
	case requested != "" && requested != checkoutAPI && !validAPIVersion(requested):
		return apiOutput{}, errors.New("use checkout or an exact Forest version such as v0.5.0")
	case ambiguous && requested == "":
		return apiOutput{}, errors.New("Forest replacement or Go workspace detected. Select checkout or an exact release explicitly with version")
	case ambiguous:
		out.Warning = "A replacement or Go workspace may override the dependency. Verify the selected API against the actual build."
	case requested != "" && p.ForestVersion != "" && p.ForestVersion != requested:
		out.Warning = "Explicit API selection differs from the Forest version required by this project."
	case requested == "" && p.Module == frameworkPath:
		out.Version = checkoutAPI
	case requested == "" && p.ForestVersion != "":
		out.Version = p.ForestVersion
	case requested == "":
		return apiOutput{}, errors.New("no declared Forest version. Run in a Forest module or select a version explicitly")
	}
	return out, nil
}

func validAPIVersion(v string) bool { return len(v) <= 128 && forestRequirement.MatchString(v) }

// Presence is enough. Never read the workspace's contents or resolve its
// replace/use paths. GOWORK=off explicitly opts out of workspace discovery.
func apiWorkspace(dir string) bool {
	switch os.Getenv("GOWORK") {
	case "off":
		return false
	case "", "auto":
	default:
		return true
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return true
	}
	for {
		if _, err := os.Lstat(filepath.Join(dir, "go.work")); !os.IsNotExist(err) {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

// CLI lookup from an application may read an already downloaded version.
// The MCP server uses only its operator-selected source directory.
func installedAPI(version string) (apiEdition, error) {
	cache := os.Getenv("GOMODCACHE")
	if cache == "" {
		if paths := filepath.SplitList(build.Default.GOPATH); len(paths) > 0 {
			cache = filepath.Join(paths[0], "pkg", "mod")
		}
	}
	if !filepath.IsAbs(cache) || !validAPIVersion(version) {
		return apiEdition{}, errAPIUnavailable
	}
	// The Forest module path is lowercase. Go escapes uppercase letters in
	// version strings with an exclamation mark and the lowercase letter.
	var escaped strings.Builder
	for _, r := range version {
		if r >= 'A' && r <= 'Z' {
			escaped.WriteByte('!')
			r += 'a' - 'A'
		}
		escaped.WriteRune(r)
	}
	root, err := openAPIRoot(filepath.Join(cache, frameworkPath+"@"+escaped.String()))
	if err != nil {
		return apiEdition{}, errAPIUnavailable
	}
	defer root.Close()
	packages, err := readAPISources(root)
	return apiEdition{"module-cache", packages}, err
}

var errAPIUnavailable = errors.New("exact Forest release unavailable locally. Build tagged API snapshots in the trusted Forest checkout with (cd docs && go run ./scripts/catalog.go) and use --api-dir with its root")

func openAPIRoot(dir string) (*os.Root, error) {
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, errors.New("expected a trusted Forest source directory without symlinks")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errors.New("cannot open the Forest source directory")
	}
	var p projectContext
	if !regularPath(root, "go.mod") || p.readModule(p.source(root, "go.mod")) != nil || p.Module != frameworkPath {
		root.Close()
		return nil, errors.New("the API source must be the Forest framework module root")
	}
	return root, nil
}

// An empty selection loads the immutable MCP snapshot. The CLI needs only
// the single selected edition. The web site's latest catalog includes
// checkout changes and deliberately is never used as a release here.
func loadAPI(dir, selection string) (apiLibrary, error) {
	root, err := openAPIRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	lib := apiLibrary{}
	if selection == "" || selection == checkoutAPI {
		packages, err := readAPISources(root)
		if err != nil {
			return nil, err
		}
		lib[checkoutAPI] = apiEdition{"source-tree", packages}
		if selection == checkoutAPI {
			return lib, nil
		}
	}
	folder := filepath.Join("docs", ".cache", "forest-api")
	d, err := root.Open(folder)
	if os.IsNotExist(err) {
		return lib, nil
	}
	if err != nil {
		return nil, errors.New("cannot read Forest release snapshots")
	}
	defer d.Close()
	entries, err := d.ReadDir(1025)
	if err != nil && !errors.Is(err, io.EOF) || len(entries) > 1024 {
		return nil, errors.New("expected a release snapshot directory with at most 1024 entries")
	}
	remaining := 64 << 20
	for _, entry := range entries {
		v, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !validAPIVersion(v) || selection != "" && selection != v {
			continue
		}
		data, err := apiReadFile(root, filepath.Join(folder, entry.Name()), min(8<<20, remaining))
		if err != nil {
			return nil, err
		}
		remaining -= len(data)
		var release apicatalog.Release
		if json.Unmarshal(data, &release) != nil || release.Version != v || len(release.Packages) == 0 {
			return nil, errors.New("invalid or mismatched Forest API snapshot")
		}
		lib[v] = apiEdition{"tag-snapshot", release.Packages}
	}
	return lib, nil
}

func apiReadFile(root *os.Root, path string, limit int) ([]byte, error) {
	badFile := errors.New("API sources must be readable regular files within the indexing limits")
	if !regularPath(root, path) {
		return nil, badFile
	}
	file, err := root.Open(path)
	if err != nil {
		return nil, badFile
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil || len(data) > limit {
		return nil, badFile
	}
	return data, nil
}

// Read only the public module. Skip nested Go modules, symlinks and generated
// output. No go list, Git operations, imports or project execution are needed.
func readAPISources(root *os.Root) ([]apicatalog.Package, error) {
	files := map[string][]byte{}
	remaining, bytesLeft := 16384, 32<<20
	var scan func(string, int) error
	scan = func(dir string, depth int) error {
		if depth > 24 {
			return errors.New("too many nested directories in API source")
		}
		d, err := root.Open(dir)
		if err != nil {
			return errors.New("cannot open API source folder")
		}
		entries, err := d.ReadDir(remaining + 1)
		d.Close()
		remaining -= len(entries)
		if err != nil && !errors.Is(err, io.EOF) || remaining < 0 {
			return errors.New("cannot index source folder or more than 16384 entries in the API source")
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				continue
			}
			path := filepath.Join(dir, name)
			if entry.IsDir() {
				if slices.Contains([]string{"vendor", "testdata", "reference", "internal", "node_modules", "cmd", "docs", "examples", "bin", "dist"}, name) {
					continue
				}
				if _, err := root.Lstat(filepath.Join(path, "go.mod")); !os.IsNotExist(err) {
					continue
				}
				if err := scan(path, depth+1); err != nil {
					return err
				}
			} else if entry.Type().IsRegular() && strings.HasSuffix(name, ".go") {
				data, err := apiReadFile(root, path, min(1<<20, bytesLeft))
				if err != nil {
					return err
				}
				bytesLeft -= len(data)
				files[filepath.ToSlash(path)] = data
			}
		}
		return nil
	}
	if err := scan(".", 0); err != nil {
		return nil, err
	}
	packages, err := apicatalog.Build(files)
	if err != nil || len(packages) == 0 {
		return nil, errors.New("cannot index the Forest checkout. Check for syntax errors or missing public declarations")
	}
	return packages, nil
}
