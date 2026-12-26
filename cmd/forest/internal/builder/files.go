package builder

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	bp "github.com/nuulabhq/goforest/blueprint"
	"go.yaml.in/yaml/v3"
)

const DefaultFile = "forest.yaml"
const lockPath = "forest/blueprint.lock.json"
const baselinePath = "forest/schema.base.json"

func digest(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
func jsonBytes(v any) []byte { b, _ := json.Marshal(v); return b }
func pretty(v any) []byte    { b, _ := json.MarshalIndent(v, "", "  "); return append(b, '\n') }

func Encode(d *bp.Document, format string) ([]byte, error) {
	switch format {
	case "yaml", "yml":
		return yaml.Marshal(d)
	case "json":
		return pretty(d), nil
	case "mermaid":
		return []byte(bp.Mermaid(d)), nil
	}
	return nil, errors.New("format must be yaml, json or mermaid")
}

func planFile(name string) bool {
	return fs.ValidPath(name) && !strings.ContainsAny(name, "\\:") && slices.Contains([]string{".yaml", ".yml", ".json"}, path.Ext(name)) && name != baselinePath && name != lockPath
}

func read(root *os.Root, name string, limit int64) ([]byte, error) {
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") {
		return nil, errors.New("expected a relative project path")
	}
	part := ""
	for _, s := range strings.Split(name, "/") {
		part = path.Join(part, s)
		info, err := root.Lstat(part)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || part == name && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("refusing non-regular path %s", part)
		}
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds size limit", name)
	}
	return data, nil
}

// Load returns nil if no plan has been saved.
func Load(dir, file string) (*bp.Document, error) {
	d, _, err := LoadRevision(dir, file)
	return d, err
}

func revision(b []byte) string {
	if b == nil {
		return "missing"
	}
	return digest(b)
}

// LoadRevision pins the plan bytes, including any manually written comments.
// A later diff of a cached proposal must not absorb concurrent user edits.
func LoadRevision(dir, file string) (*bp.Document, string, error) {
	if !planFile(file) {
		return nil, "", errors.New("expected a relative .yaml or .json plan file")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	b, err := read(root, file, bp.MaxBytes)
	if err != nil || b == nil {
		return nil, revision(b), err
	}
	d, err := bp.Decode(b)
	return d, revision(b), err
}

type change struct {
	path          string
	before, after []byte
}

func put(root *os.Root, name string, data []byte, mode fs.FileMode) error {
	if data == nil {
		return root.Remove(name)
	}
	if err := root.MkdirAll(path.Dir(name), 0755); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(name), ".forest-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(data)
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

// Re-check all preconditions under a workspace lock. Publish the manifest last.
// A write failure restores the previous files, leaving hand-written code alone.
func commit(root *os.Root, changes []change) error {
	if len(changes) == 0 {
		return nil
	}
	guard, err := root.OpenFile(".forest-build.lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("cannot lock workspace: %w", err)
	}
	guard.Close()
	defer root.Remove(".forest-build.lock")
	modes := make([]fs.FileMode, len(changes))
	for i, c := range changes {
		b, err := read(root, c.path, 32<<20)
		if err != nil {
			return err
		}
		if (b == nil) != (c.before == nil) || digest(b) != digest(c.before) {
			return fmt.Errorf("%s changed during preview, retry", c.path)
		}
		modes[i] = 0644
		if b != nil {
			info, err := root.Stat(c.path)
			if err != nil {
				return err
			}
			modes[i] = info.Mode().Perm()
		}
	}
	for i, c := range changes {
		if digest(c.before) == digest(c.after) && (c.before == nil) == (c.after == nil) {
			continue
		}
		if err := put(root, c.path, c.after, modes[i]); err != nil {
			for j := i - 1; j >= 0; j-- {
				old := changes[j]
				if digest(old.before) != digest(old.after) {
					err = errors.Join(err, put(root, old.path, old.before, modes[j]))
				}
			}
			return err
		}
	}
	return nil
}

func planBytes(d *bp.Document, file string) ([]byte, error) {
	if !planFile(file) {
		return nil, errors.New("invalid plan filename")
	}
	b, err := Encode(d, strings.TrimPrefix(path.Ext(file), "."))
	if len(b) > bp.MaxBytes {
		return nil, errors.New("plan exceeds 2 MiB")
	}
	return b, err
}

// Save writes a new plan or updates exactly the reviewed revision. An imported
// catalog is retained separately as the starting point for future migrations.
func Save(dir, file string, d, previous, baseline *bp.Document) error {
	return save(dir, file, d, previous, baseline, "")
}

// SaveRevision compares the exact prior contents again inside the staged write.
func SaveRevision(dir, file string, d, previous *bp.Document, expected string) error {
	if expected == "" {
		return errors.New("missing plan revision")
	}
	return save(dir, file, d, previous, nil, expected)
}

func save(dir, file string, d, previous, baseline *bp.Document, expected string) error {
	if err := bp.Validate(d); err != nil {
		return err
	}
	next, err := planBytes(d, file)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	raw, err := read(root, file, bp.MaxBytes)
	if err != nil {
		return err
	}
	if expected != "" && revision(raw) != expected {
		return errors.New("saved plan changed, review a fresh proposal")
	}
	if raw == nil && previous != nil {
		return errors.New("plan removed, retry")
	}
	if raw != nil {
		if previous == nil {
			return fmt.Errorf("%s exists, review changes before updating", file)
		}
		actual, err := bp.Decode(raw)
		if err != nil || string(jsonBytes(previous)) != string(jsonBytes(actual)) {
			return errors.New("plan changed, retry")
		}
	}
	changes := []change{{file, raw, next}}
	if baseline != nil {
		changes = append(changes, change{baselinePath, nil, pretty(baseline)})
	}
	return commit(root, changes)
}
