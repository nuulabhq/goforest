package registry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/plugin/manifest"
	"golang.org/x/mod/semver"
)

const (
	indexFile = "index.json"
	maxIndex  = 2 << 20
)

var validDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

type Index struct {
	SchemaVersion int     `json:"schema_version"`
	Entries       []Entry `json:"entries"`
}

type Entry struct {
	ID          string   `json:"id"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Forest      string   `json:"forest"`
	Features    []string `json:"features"`
	Tier        string   `json:"tier"`
	SHA256      string   `json:"sha256"`
}

func (b Bundle) Entry(tier string) Entry {
	m := b.Manifest
	return Entry{ID: m.ID, Version: m.Version, Description: m.Description, Forest: m.Forest,
		Features: slices.Clone(m.Features), Tier: tier, SHA256: b.SHA256}
}

// Trust is a consumer-maintained list of reviewed owner/name@vX.Y.Z releases
// and their exact SHA-256 digests. Never populate it from the fetched index.
type Trust map[string]string

func (e Entry) WithTrust(pins Trust) Entry {
	e.Tier = "community"
	if validDigest.MatchString(e.SHA256) && pins[e.ID+"@"+e.Version] == e.SHA256 {
		e.Tier = "verified"
	}
	return e
}

func (e Entry) Matches(query string) bool {
	haystack := strings.ToLower(e.ID + " " + e.Description + " " + strings.Join(e.Features, " "))
	for _, term := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(haystack, term) {
			return false
		}
	}
	return true
}

func sortEntries(entries []Entry) {
	slices.SortFunc(entries, func(a, b Entry) int {
		if a.ID != b.ID {
			return strings.Compare(a.ID, b.ID)
		}
		return semver.Compare(b.Version, a.Version)
	})
}

func parseIndex(data []byte) (Index, error) {
	var idx Index
	if err := json.Unmarshal(data, &idx); err != nil || idx.SchemaVersion != formatVersion || idx.Entries == nil {
		return Index{}, errors.New("invalid plugin registry index")
	}
	seen := make(map[string]bool)
	for i, e := range idx.Entries {
		header := manifest.Manifest{SchemaVersion: manifest.Version, ID: e.ID, Version: e.Version,
			Forest: e.Forest, Description: e.Description, Features: e.Features}
		key := e.ID + "@" + e.Version
		if header.Validate() != nil || !validDigest.MatchString(e.SHA256) || seen[key] {
			return Index{}, fmt.Errorf("invalid or duplicate plugin registry entry %d", i)
		}
		seen[key] = true
		idx.Entries[i] = e.WithTrust(nil)
	}
	sortEntries(idx.Entries)
	return idx, nil
}

// Search downloads only the index. Matches are grouped by name with newest
// versions first. External registries cannot confer official or verified status.
func Search(ctx context.Context, source, query string) ([]Entry, error) {
	data, err := read(ctx, source, indexFile, maxIndex)
	if err != nil {
		return nil, err
	}
	idx, err := parseIndex(data)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(idx.Entries, func(e Entry) bool { return !e.Matches(query) }), nil
}

// Fetch reads an exact owner/name@vX.Y.Z release or the newest owner/name.
// Use the returned digest to pin the preview before enabling a plugin.
func Fetch(ctx context.Context, source, ref string) (Bundle, error) {
	id, ver, pinned := strings.Cut(ref, "@")
	if !manifest.ValidID(id) || pinned && !manifest.ValidVersion(ver) {
		return Bundle{}, errors.New("expected publisher/name or publisher/name@vX.Y.Z")
	}
	entries, err := Search(ctx, source, id)
	if err != nil {
		return Bundle{}, err
	}
	for _, e := range entries {
		if e.ID != id || pinned && e.Version != ver {
			continue
		}
		data, err := read(ctx, source, e.SHA256+".json", maxBlob)
		if err != nil {
			return Bundle{}, err
		}
		if digest(data) != e.SHA256 {
			return Bundle{}, errors.New("registry release SHA-256 mismatch")
		}
		var blob release
		if err := json.Unmarshal(data, &blob); err != nil || blob.SchemaVersion != formatVersion {
			return Bundle{}, errors.New("invalid plugin registry release")
		}
		b, err := Pack(blob.Files)
		if err != nil {
			return Bundle{}, err
		}
		m := b.Manifest
		if b.SHA256 != e.SHA256 || m.ID != id || m.Version != e.Version || m.Forest != e.Forest ||
			m.Description != e.Description || !slices.Equal(m.Features, e.Features) {
			return Bundle{}, errors.New("registry index differs from plugin release")
		}
		return b, nil
	}
	return Bundle{}, fmt.Errorf("no registry release for %s", ref)
}

// Publish adds an immutable version to a local static registry. Only the index
// changes in place. It is replaced after the release is fully written.
func Publish(dir string, b Bundle) (Entry, error) {
	if err := b.Verify(); err != nil {
		return Entry{}, err
	}
	if err := b.Scan().Enforce(false); err != nil {
		return Entry{}, err
	}
	if !localDir(dir) {
		return Entry{}, errors.New("publish to a local registry directory")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return Entry{}, err
	}
	root, err := openDir(dir)
	if err != nil {
		return Entry{}, err
	}
	defer root.Close()
	const lock = ".publish.lock"
	f, err := root.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Entry{}, fmt.Errorf("cannot lock registry for publication: %w", err)
	}
	f.Close()
	defer root.Remove(lock)
	idx := Index{SchemaVersion: formatVersion}
	data, err := readLocal(root, indexFile, maxIndex)
	if err == nil {
		idx, err = parseIndex(data)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Entry{}, err
	}
	e := b.Entry("community")
	for _, existing := range idx.Entries {
		if e.ID == existing.ID && e.Version == existing.Version {
			return Entry{}, fmt.Errorf("plugin release %s@%s already exists", e.ID, e.Version)
		}
	}
	idx.Entries = append(idx.Entries, e)
	sortEntries(idx.Entries)
	data, err = json.MarshalIndent(idx, "", "  ")
	if err != nil || len(data) > maxIndex {
		return Entry{}, errors.New("registry index exceeds 2 MiB")
	}
	path := e.SHA256 + ".json"
	raw := encode(b.Files)
	// A prior failed index replacement can leave a complete orphan blob.
	if existing, err := readLocal(root, path, maxBlob); errors.Is(err, fs.ErrNotExist) {
		if err := writeNew(root, path, raw); err != nil {
			return Entry{}, err
		}
	} else if err != nil || !bytes.Equal(existing, raw) {
		return Entry{}, errors.New("refusing to overwrite a plugin release")
	}
	tmp := ".index-" + rand.Text()
	if err := writeNew(root, tmp, data); err != nil {
		return Entry{}, err
	}
	defer root.Remove(tmp)
	if err := root.Rename(tmp, indexFile); err != nil {
		return Entry{}, err
	}
	return e, nil
}

func writeNew(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		root.Remove(name)
	}
	return err
}
