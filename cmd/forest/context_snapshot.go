package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type sourceSnapshot struct {
	project string
	files   map[string][sha256.Size]byte
}

// Snapshot IDs are opaque and session-local. Never expose file hashes, contents,
// environment files or paths through symlinks. Refuse an incomplete baseline.
func snapshotSources(dir string) (sourceSnapshot, error) {
	var s = sourceSnapshot{project: dir, files: make(map[string][sha256.Size]byte)}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return s, err
	}
	defer root.Close()
	budget := int64(16 << 20)
	entries := 0
	err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		entries++
		if entries > 16000 {
			return errors.New("workspace too large")
		}
		if path == "." {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "bin" || name == "dist" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() || (!strings.HasSuffix(name, ".go") && name != "go.mod" && name != "go.sum") {
			return nil
		}
		if len(path) > 384 || len(s.files) >= 2048 {
			return errors.New("source inventory too large")
		}
		rel := filepath.FromSlash(path)
		if !regularPath(root, rel) {
			return errors.New("unsupported source path")
		}
		f, e := root.Open(rel)
		if e != nil {
			return e
		}
		defer f.Close()
		h := sha256.New()
		n, e := io.Copy(h, io.LimitReader(f, budget+1))
		if e != nil {
			return e
		}
		budget -= n
		if budget < 0 {
			return errors.New("source budget exceeded")
		}
		s.files[path] = [sha256.Size]byte(h.Sum(nil))
		return nil
	})
	if err != nil {
		return s, errors.New("snapshot requires readable Go sources within inspection limits")
	}
	return s, nil
}

// Caller holds the server lock. Keep only the most recent cursor per project.
func (c *cliServer) projectSnapshot(dir string, in contextInput) (projectContext, error) {
	if !in.Snapshot && in.Since == "" {
		return inspectContext(dir, in.Brief)
	}
	var out projectContext
	prev, ok := c.snapshots[in.Since]
	if in.Since != "" && (!ok || prev.project != dir) {
		return out, errors.New("unknown cursor for this project, request a fresh snapshot")
	}
	current, err := snapshotSources(dir)
	if err != nil {
		return out, err
	}
	if in.Since == "" {
		out, err = inspectContext(dir, in.Brief)
		if err != nil {
			return out, err
		}
	} else {
		out.SchemaVersion = 1
		out.Features = []string{}
		out.Modules = []string{}
		out.Commands = []string{}
		out.Files = []string{}
		for p, h := range current.files {
			if old, ok := prev.files[p]; !ok || old != h {
				out.Changed = append(out.Changed, p)
			}
		}
		for p := range prev.files {
			if _, ok := current.files[p]; !ok {
				out.Removed = append(out.Removed, p)
			}
		}
		slices.Sort(out.Changed)
		slices.Sort(out.Removed)
		out.Unchanged = len(out.Changed)+len(out.Removed) == 0
		if len(out.Changed)+len(out.Removed) > 100 {
			return projectContext{}, errors.New("too many changes, request a fresh snapshot")
		}
	}
	if c.snapshots == nil {
		c.snapshots = make(map[string]sourceSnapshot)
	}
	for key, old := range c.snapshots {
		if old.project == dir {
			delete(c.snapshots, key)
		}
	}
	if len(c.snapshots) >= 16 {
		return projectContext{}, errors.New("snapshot project limit reached")
	}
	var b [12]byte
	rand.Read(b[:])
	out.Snapshot = hex.EncodeToString(b[:])
	c.snapshots[out.Snapshot] = current
	return out, nil
}
