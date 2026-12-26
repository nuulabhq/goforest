package builder

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	bp "github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/blueprint/dbschema"
	"github.com/nuulabhq/goforest/blueprint/generate"
	"github.com/nuulabhq/goforest/blueprint/migrate"
	"github.com/nuulabhq/goforest/blueprint/mobile"
	"github.com/nuulabhq/goforest/version"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

type Config struct {
	Root, File, Module, ForestDir, Revision string
	Extras                                  []string
	Save                                    bool
	Baseline                                *bp.Document
}

type manifest struct {
	Version  int               `json:"version"`
	Document bp.Document       `json:"document"`
	Extras   []string          `json:"extras,omitempty"`
	Files    map[string]string `json:"files"`
	Steps    []migrate.Step    `json:"steps,omitempty"`
}

type Preview struct {
	ID         string   `json:"id"`
	Models     int      `json:"models"`
	Readable   int      `json:"readable"`
	Writable   int      `json:"writable"`
	Migrations int      `json:"migrations"`
	Statements int      `json:"statements"`
	Extras     []string `json:"extras,omitempty"`
	Create     []string `json:"create,omitempty"`
	Update     []string `json:"update,omitempty"`
	Remove     []string `json:"remove,omitempty"`
	Blocked    []string `json:"blocked,omitempty"`
	SQL        string   `json:"sql,omitempty"`
	changes    []change
	root       string
}

func (p Preview) Apply() error {
	if len(p.Blocked) != 0 {
		return errors.New("build blocked, resolve reported issues before writing")
	}
	root, err := os.OpenRoot(p.root)
	if err != nil {
		return err
	}
	defer root.Close()
	return commit(root, p.changes)
}

func loadManifest(root *os.Root) (manifest, []byte, error) {
	var m manifest
	raw, err := read(root, lockPath, 32<<20)
	if err != nil || raw == nil {
		return m, nil, err
	}
	if json.Unmarshal(raw, &m) != nil || m.Version != 1 || m.Files == nil || bp.Validate(&m.Document) != nil {
		return m, nil, errors.New("invalid forest/blueprint.lock.json, restore the reviewed manifest")
	}
	for i, s := range m.Steps {
		if s.Version != fmt.Sprintf("%06d", i+1) || digest([]byte((dbschema.Plan{Up: s.Up, Down: s.Down}).SQL())) != m.Files[migrationPath(s.Version)] {
			return m, nil, errors.New("migration history does not match the locked SQL")
		}
	}
	return m, raw, nil
}

func migrationPath(v string) string { return "forest/migrations/" + v + ".sql" }

func render(d bp.Document, mod string, extras []string, steps []migrate.Step) (map[string]string, error) {
	has := func(key string) bool { return slices.Contains(extras, key) }
	files, err := generate.Render(d, mod, generate.Options{SDK: has("sdk"), Admin: has("admin"), Policies: has("policies"), Events: has("events"), Tests: has("tests"), Seed: has("seed"), Factories: has("factories")})
	if err != nil {
		return nil, err
	}
	for _, target := range []string{"swift", "kotlin", "dart"} {
		if has("sdk-" + target) {
			native, e := mobile.Render(d, target)
			if e != nil {
				return nil, e
			}
			maps.Copy(files, native)
		}
	}
	if d.REST {
		spec, err := api.OpenAPI(d)
		if err != nil {
			return nil, err
		}
		files["forest/openapi.json"] = string(pretty(spec))
	}
	if d.GraphQL {
		sdl, err := api.SDL(d)
		if err != nil {
			return nil, err
		}
		files["forest/schema.graphql"] = sdl
	}
	files["forest/schema.mmd"] = bp.Mermaid(&d)
	for _, step := range steps {
		files[migrationPath(step.Version)] = (dbschema.Plan{Up: step.Up, Down: step.Down}).SQL()
	}
	b, err := migrate.Render(d.Database, steps)
	if err != nil {
		return nil, err
	}
	files["cmd/forestmigrate/main.go"] = string(b)
	return files, nil
}

const forest = "github.com/nuulabhq/goforest"

func checkout(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil || modfile.ModulePath(b) != forest {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, "blueprint", "api", "api.go"))
	return err == nil
}

// Development binaries can discover their own source checkout. No module
// replacement is taken from a document or from an MCP argument.
func source() string {
	if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
		dir := filepath.Clean(filepath.Join(filepath.Dir(file), "../../../.."))
		if checkout(dir) {
			return dir
		}
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(filepath.Dir(exe))
		if checkout(dir) {
			return dir
		}
	}
	return ""
}

func goModule(raw []byte, c Config) (string, []byte, error) {
	mod := c.Module
	if raw == nil {
		if mod == "" {
			mod = "example.com/forestapp"
		}
		if err := module.CheckImportPath(mod); err != nil {
			return "", nil, err
		}
		raw = []byte("module " + mod + "\n\ngo 1.26.0\n")
	}
	f, err := modfile.Parse("go.mod", raw, nil)
	if err != nil || f.Module == nil {
		return "", nil, errors.New("invalid project go.mod")
	}
	if mod != "" && mod != f.Module.Mod.Path {
		return "", nil, errors.New("--module conflicts with go.mod")
	}
	mod = f.Module.Mod.Path
	if mod == forest {
		return "", nil, errors.New("run in an application directory, outside the framework module")
	}
	dirty := false
	if !slices.ContainsFunc(f.Require, func(r *modfile.Require) bool { return r.Mod.Path == forest }) {
		if err := f.AddRequire(forest, "v"+version.Dependency()); err != nil {
			return "", nil, err
		}
		dirty = true
	}
	found := false
	for _, r := range f.Replace {
		if r.Old.Path == forest {
			found = true
		}
	}
	dir := c.ForestDir
	if dir == "" && !found && version.String() == version.Development {
		dir = source()
	}
	if dir != "" {
		dir, err = filepath.Abs(dir)
		if err != nil || !checkout(dir) {
			return "", nil, errors.New("--forest-dir must point at a Forest checkout with Blueprint support")
		}
		dir = filepath.ToSlash(dir)
		if !slices.ContainsFunc(f.Replace, func(r *modfile.Replace) bool { return r.Old.Path == forest && r.New.Path == dir }) {
			if err := f.AddReplace(forest, "", dir, ""); err != nil {
				return "", nil, err
			}
			dirty = true
		}
	}
	if !dirty {
		return mod, raw, nil
	}
	data, err := f.Format()
	return mod, data, err
}

var All = []string{"admin", "events", "factories", "policies", "sdk", "seed", "tests"}

// Prepare computes a deterministic write set without running project code.
// The digest includes current contents, permissions in the plan, and outputs.
func Prepare(c Config, d *bp.Document) (Preview, error) {
	p := Preview{root: c.Root}
	if err := bp.Validate(d); err != nil {
		return p, err
	}
	root, err := os.OpenRoot(c.Root)
	if err != nil {
		return p, err
	}
	defer root.Close()
	old, raw, err := loadManifest(root)
	if err != nil {
		return p, err
	}
	if c.File == "" {
		c.File = DefaultFile
	}
	if !planFile(c.File) {
		return p, errors.New("invalid plan filename")
	}
	inputs := map[string]string{}
	track := func(name string, b, after []byte) {
		inputs[name] = fmt.Sprintf("%t:%s:%s", b != nil, digest(b), digest(after))
		p.changes = append(p.changes, change{name, b, after})
		if (b == nil) == (after == nil) && digest(b) == digest(after) {
			return
		}
		switch {
		case b == nil:
			p.Create = append(p.Create, name)
		case after == nil:
			p.Remove = append(p.Remove, name)
		default:
			p.Update = append(p.Update, name)
		}
	}
	current, err := read(root, c.File, bp.MaxBytes)
	if err != nil {
		return p, err
	}
	if c.Revision != "" && revision(current) != c.Revision {
		return p, errors.New("saved plan changed, create a fresh proposal")
	}
	next := current
	if c.Save {
		next, err = planBytes(d, c.File)
		if err != nil {
			return p, err
		}
		if current != nil {
			existing, err := bp.Decode(current)
			if err != nil {
				return p, err
			}
			if string(jsonBytes(existing)) == string(jsonBytes(d)) {
				next = current
			}
		}
	}
	track(c.File, current, next)
	prev := &old.Document
	baseline, err := read(root, baselinePath, bp.MaxBytes)
	if err != nil {
		return p, err
	}
	if raw == nil {
		prev = c.Baseline
		if baseline != nil {
			prev, err = bp.Decode(baseline)
			if err != nil {
				return p, err
			}
			track(baselinePath, baseline, baseline)
		} else if prev != nil {
			track(baselinePath, nil, pretty(prev))
		}
	}
	delta, err := dbschema.Diff(prev, d)
	if err != nil {
		return p, err
	}
	p.Models = len(d.Models)
	for _, m := range d.Models {
		if api.CanRead(m) {
			p.Readable++
		}
		if api.CanWrite(m) {
			p.Writable++
		}
	}
	p.Blocked = append(slices.Clone(d.Questions), delta.Blocked...)
	p.Statements = len(delta.Up)
	steps := slices.Clone(old.Steps)
	if len(delta.Up) > 0 {
		steps = append(steps, migrate.Step{Version: fmt.Sprintf("%06d", len(steps)+1), Up: delta.Up, Down: delta.Down})
		p.SQL = delta.SQL()
	}
	p.Migrations = len(steps)
	beforeMod, err := read(root, "go.mod", bp.MaxBytes)
	if err != nil {
		return p, err
	}
	mod, afterMod, err := goModule(beforeMod, c)
	if err != nil {
		return p, err
	}
	track("go.mod", beforeMod, afterMod)
	extras := append(slices.Clone(old.Extras), c.Extras...)
	for _, x := range extras {
		if slices.Contains(nativeExtras, x) && !slices.Contains(extras, "sdk") {
			extras = append(extras, "sdk")
		}
		if !slices.Contains(All, x) && !slices.Contains(nativeExtras, x) {
			return p, fmt.Errorf("unknown generation option %q", x)
		}
	}
	slices.Sort(extras)
	extras = slices.Compact(extras)
	p.Extras = extras
	files, err := render(*d, mod, extras, steps)
	if err != nil {
		return p, err
	}
	locked := manifest{Version: 1, Document: *d, Files: map[string]string{}, Extras: extras, Steps: steps}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if name == c.File {
			return p, errors.New("plan path overlaps generated output")
		}
		before, err := read(root, name, 32<<20)
		if err != nil {
			return p, err
		}
		after := []byte(files[name])
		if strings.HasPrefix(name, "internal/foresthooks/") {
			if before != nil {
				after = before
			}
		} else {
			locked.Files[name] = digest(after)
			if before != nil && digest(before) != digest(after) && old.Files[name] != digest(before) {
				p.Blocked = append(p.Blocked, "edited or unowned file: "+name)
			}
		}
		track(name, before, after)
	}
	// Only these optional, known paths can disappear. Never trust a lock file
	// to nominate a file for deletion.
	for _, name := range []string{"forest/openapi.json", "forest/schema.graphql"} {
		if _, ok := files[name]; ok || old.Files[name] == "" {
			continue
		}
		b, err := read(root, name, 32<<20)
		if err != nil {
			return p, err
		}
		if b != nil && digest(b) != old.Files[name] {
			p.Blocked = append(p.Blocked, "edited file: "+name)
		}
		track(name, b, nil)
	}
	data := pretty(locked)
	if len(data) > 32<<20 {
		return p, errors.New("manifest exceeds 32 MiB")
	}
	track(lockPath, raw, data)
	p.ID = digest(jsonBytes(inputs))
	return p, nil
}

// Repair only restores missing output from the last successful build.
// Pending schema edits and hand-edited generated files require review.
func Repair(c Config) (Preview, error) {
	d, err := Load(c.Root, c.File)
	if err != nil || d == nil {
		return Preview{}, errors.New("repair requires the saved plan")
	}
	p, err := Prepare(c, d)
	if err != nil {
		return p, err
	}
	if len(p.Update) != 0 || len(p.Remove) != 0 || slices.Contains(p.Create, lockPath) || p.Statements > 0 {
		return p, errors.New("repair requires an unchanged plan and intact build manifest")
	}
	return p, p.Apply()
}
