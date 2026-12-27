package security

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const (
	maxPackageFile  = 2 << 20
	maxPackageBytes = 16 << 20
	maxPackageFiles = 2048
	maxEntries      = 8192
	maxDepth        = 32
)

// ScanDir inspects a local package without loading dependencies or running
// code. Only .git and node_modules directories are excluded and listed in
// Report.Skipped. All other files, including dist and vendor, go to Scan.
//
// The tree must contain regular UTF-8 text files. Executable entries must
// be JS/TS files with a recognized interpreter if they use a shebang.
// Limits are 2 MiB per file, 16 MiB total, 2048 files, 8192 entries and
// 32 directory levels.
// An incomplete read returns an error instead of a partial report.
func ScanDir(dir string) (Report, error) {
	if dir == "" {
		return Report{}, errors.New("provide a package directory")
	}
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil {
		return Report{}, err
	}
	if !info.IsDir() {
		return Report{}, errors.New("expected a package directory, not a file or symlink")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Report{}, err
	}
	defer root.Close()

	s := directoryScan{root: root, files: make(map[string]string)}
	if err := s.walk(".", info, 0); err != nil {
		return Report{}, err
	}
	if len(s.files) == 0 {
		return Report{}, errors.New("package has no files to scan outside .git and node_modules")
	}
	report := Scan(s.files)
	// Length-prefix paths and contents so neither filenames nor data can
	// introduce ambiguous boundaries. Only inspected files are covered.
	digest := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(s.files)) {
		data := s.files[name]
		fmt.Fprintf(digest, "%d:%s%d:", len(name), name, len(data))
		io.WriteString(digest, data)
	}
	report.SourceSHA256 = fmt.Sprintf("%x", digest.Sum(nil))
	slices.Sort(s.skipped)
	report.Skipped = s.skipped
	return report, nil
}

type directoryScan struct {
	root    *os.Root
	files   map[string]string
	skipped []string
	entries int
	total   int64
}

func (s *directoryScan) walk(name string, info fs.FileInfo, depth int) error {
	if !info.IsDir() && !info.Mode().IsRegular() {
		return fmt.Errorf("cannot scan symlink or special file %q", name)
	}
	if info.IsDir() {
		if depth > maxDepth {
			return fmt.Errorf("package exceeds %d directory levels", maxDepth)
		}
		if base := path.Base(name); base == ".git" || base == "node_modules" {
			s.skipped = append(s.skipped, name)
			return nil
		}
	}

	// Avoid blocking if an entry is replaced by a FIFO between Lstat and
	// OpenFile. Check identity before using the opened file or directory.
	f, err := s.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return fmt.Errorf("package entry %q changed during scan", name)
	}
	if !info.IsDir() {
		return s.read(name, f, info)
	}

	// WalkDir would read an entire directory before enforcing the entry cap.
	for {
		entries, readErr := f.ReadDir(64)
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		s.entries += len(entries)
		if s.entries > maxEntries {
			return fmt.Errorf("package exceeds %d directory entries", maxEntries)
		}
		for _, entry := range entries {
			base := entry.Name()
			if !utf8.ValidString(base) || strings.Contains(base, "\\") || strings.IndexFunc(base, unicode.IsControl) >= 0 {
				return fmt.Errorf("unsupported package entry name %q", base)
			}
			child := path.Join(name, base)
			st, err := s.root.Lstat(child)
			if err != nil {
				return err
			}
			if err := s.walk(child, st, depth+1); err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			return nil
		}
	}
}

func (s *directoryScan) read(name string, f *os.File, info fs.FileInfo) error {
	if len(s.files) >= maxPackageFiles {
		return fmt.Errorf("package exceeds %d files", maxPackageFiles)
	}
	budget := min(maxPackageFile, maxPackageBytes-s.total)
	if info.Size() > budget {
		return fmt.Errorf("package exceeds 2 MiB per file or 16 MiB total at %q", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, budget+1))
	if err != nil {
		return err
	}
	if int64(len(data)) != info.Size() {
		return fmt.Errorf("package file %q changed during scan", name)
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return fmt.Errorf("cannot inspect binary or non-UTF-8 package file %q", name)
	}
	script := bytes.HasPrefix(data, []byte("#!"))
	if script {
		// An executable may be named like ordinary source while selecting
		// an entirely different interpreter.
		first, _, _ := bytes.Cut(data[2:], []byte("\n"))
		switch strings.TrimSpace(string(first)) {
		case "/usr/bin/env node", "/usr/bin/node", "/usr/local/bin/node",
			"/usr/bin/env ts-node", "/usr/bin/env tsx", "/usr/bin/env bun":
		default:
			return fmt.Errorf("unsupported script interpreter in %q", name)
		}
	}
	if info.Mode().Perm()&0111 != 0 || script {
		switch strings.ToLower(path.Ext(name)) {
		case ".js", ".ts", ".cjs", ".mjs", ".cts", ".mts", ".jsx", ".tsx":
		default:
			return fmt.Errorf("cannot inspect executable package file %q", name)
		}
	}
	s.total += int64(len(data))
	s.files[name] = string(data)
	return nil
}
