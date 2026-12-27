// Package registry reads and publishes static, content-addressed Forest plugin
// releases. Reading, inspecting and publishing never runs plugin code. A digest
// identifies the source bytes. It does not make the publisher trustworthy.
package registry

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nuulabhq/goforest/plugin/manifest"
	"github.com/nuulabhq/goforest/plugin/security"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

const (
	formatVersion = 1
	maxFiles      = 128
	maxFile       = 1 << 20
	maxSource     = 2 << 20
	// json.Marshal escapes control characters to six bytes.
	maxBlob = 6*maxSource + 1<<16
)

type Bundle struct {
	Manifest manifest.Manifest `json:"manifest"`
	Files    map[string]string `json:"files"`
	SHA256   string            `json:"sha256"`
}

// No independent copy of the manifest or mutable registry metadata goes into
// a release. The digest covers the exact JSON downloaded from a static host.
type release struct {
	SchemaVersion int               `json:"schema_version"`
	Files         map[string]string `json:"files"`
}

func encode(files map[string]string) []byte {
	data, _ := json.Marshal(release{SchemaVersion: formatVersion, Files: files})
	return data
}

func digest(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

var (
	goFile = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*\.go$`)
	asset  = regexp.MustCompile(`^(sdk/[A-Za-z][A-Za-z0-9_.-]*\.ts|migrations/[A-Za-z0-9][A-Za-z0-9_.-]*\.sql)$`)
)

func allowed(name string) bool {
	switch name {
	case manifest.Filename, "go.mod", "go.sum", "README.md", "LICENSE", "LICENSE.md", "blueprint.json", "blueprint.yaml",
		"sdk/actions.json", "sdk/forest.schema.json", "migrations/history.json":
		return true
	}
	// Ensure packages published on Unix can also be installed on Windows.
	return len(name) <= 160 && module.CheckFilePath(name) == nil && (goFile.MatchString(name) || asset.MatchString(name))
}

// Pack snapshots a set of UTF-8 source files using slash-separated paths.
// A local replace for the checkout is a development setting, not a dependency
// a publisher may impose on the consumer.
func Pack(files map[string]string) (Bundle, error) {
	if len(files) > maxFiles || files["plugin.go"] == "" {
		return Bundle{}, errors.New("plugin needs plugin.go and at most 128 files")
	}
	files = maps.Clone(files)
	seen := make(map[string]bool)
	total := 0
	for name, data := range files {
		total += len(data)
		key := strings.ToLower(name)
		if !allowed(name) || seen[key] || len(data) > maxFile || total > maxSource ||
			!utf8.ValidString(data) || strings.IndexByte(data, 0) != -1 {
			return Bundle{}, fmt.Errorf("invalid, duplicate or oversized plugin file %.180q", name)
		}
		seen[key] = true
		if goFile.MatchString(name) {
			src, err := parser.ParseFile(token.NewFileSet(), name, data, parser.SkipObjectResolution)
			if err != nil || (src.Name.Name != "plugin" && !(strings.HasSuffix(name, "_test.go") && src.Name.Name == "plugin_test")) {
				return Bundle{}, fmt.Errorf("expected valid Go source in package plugin in %s", name)
			}
		}
	}
	if data, ok := files["go.mod"]; ok {
		mod, err := modfile.Parse("go.mod", []byte(data), nil)
		if err != nil || mod.Module == nil {
			return Bundle{}, errors.New("invalid plugin go.mod")
		}
		if len(mod.Replace) > 0 {
			const forest = "github.com/nuulabhq/goforest"
			r := mod.Replace[0]
			if len(mod.Replace) != 1 || r.Old.Path != forest || r.New.Version != "" {
				return Bundle{}, errors.New("remove plugin go.mod replacements before publishing")
			}
			if err := mod.DropReplace(forest, r.Old.Version); err != nil {
				return Bundle{}, err
			}
			mod.Cleanup()
			normalized, err := mod.Format()
			if err != nil {
				return Bundle{}, err
			}
			files["go.mod"] = string(normalized)
		}
	}
	m, err := manifest.Parse([]byte(files[manifest.Filename]))
	if err != nil {
		return Bundle{}, err
	}
	return Bundle{Manifest: m, Files: files, SHA256: digest(encode(files))}, nil
}

// Verify checks all files, including that the manifest matches the pinned
// source bytes. The host separately checks Manifest.Compatible at installation.
func (b Bundle) Verify() error {
	parsed, err := Pack(b.Files)
	if err != nil {
		return err
	}
	if parsed.SHA256 != b.SHA256 || !maps.Equal(parsed.Files, b.Files) || !reflect.DeepEqual(parsed.Manifest, b.Manifest) {
		return errors.New("plugin bundle differs from its manifest or SHA-256")
	}
	return nil
}

// ReadDir collects the source allowlist only. Workspace files, VCS metadata,
// build output and environment files never enter a published bundle.
func ReadDir(dir string) (Bundle, error) {
	root, err := openDir(dir)
	if err != nil {
		return Bundle{}, err
	}
	defer root.Close()
	files := make(map[string]string)
	total := 0
	for _, sub := range []string{".", "sdk", "migrations"} {
		stat, err := root.Lstat(sub)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !stat.IsDir() {
			return Bundle{}, fmt.Errorf("expected regular directory %s", sub)
		}
		d, err := root.Open(sub)
		if err != nil {
			return Bundle{}, err
		}
		entries, err := d.ReadDir(1025)
		d.Close()
		if err != nil && !errors.Is(err, io.EOF) || len(entries) > 1024 {
			return Bundle{}, fmt.Errorf("cannot list plugin directory %s within size limit", sub)
		}
		for _, entry := range entries {
			name := filepath.ToSlash(filepath.Join(sub, entry.Name()))
			if !allowed(name) {
				continue
			}
			data, err := readLocal(root, name, maxFile)
			if err != nil {
				return Bundle{}, err
			}
			total += len(data)
			if total > maxSource || len(files) >= maxFiles {
				return Bundle{}, errors.New("plugin exceeds 2 MiB or 128 files")
			}
			files[name] = string(data)
		}
	}
	return Pack(files)
}

func openDir(dir string) (*os.Root, error) {
	dir = filepath.Clean(dir)
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, errors.New("expected an ordinary directory, not a symlink")
	}
	return os.OpenRoot(dir)
}

func readLocal(root *os.Root, name string, max int64) ([]byte, error) {
	st, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > max {
		return nil, fmt.Errorf("plugin source %s is not a regular file within size limit", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return nil, fmt.Errorf("plugin file %s changed while reading", name)
	}
	return limited(f, max)
}

func limited(r io.Reader, max int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, errors.New("registry data exceeds size limit")
	}
	return data, nil
}

// Scan applies the local source policy. Call Verify separately when accepting
// a bundle from outside the registry reader.
func (b Bundle) Scan() security.Report { return security.Scan(b.Files) }
