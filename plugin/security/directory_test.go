package security

import (
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func writeScanFile(t *testing.T, dir, name, text string) string {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestScanDirSnapshot(t *testing.T) {
	dir := t.TempDir()
	source := map[string]string{
		"go.mod":              "module example.org/trails\ngo 1.26\n",
		"go.sum":              "",
		"vendor/dep/lib.go":   "package dep\nimport _ \"os/exec\"\n",
		"web/package.json":    `{"name":"trails","version":"1.0.0"}`,
		"web/src/index.ts":    "export const x = 1",
		"web/dist/main.js":    "fetch('/')",
		"web/dist/cli.mjs":    "#!/usr/bin/env node\nconsole.log('ready')",
		"web/dist/compat.cjs": "module.exports = {}",
		"db/001.sql":          "SELECT 1",
		"src/extra.unknown":   "review me",
	}
	for name, data := range source {
		writeScanFile(t, dir, name, data)
	}
	writeScanFile(t, dir, "web/node_modules/dependency/binary", "\x00")
	writeScanFile(t, dir, ".git/objects/binary", "\x00")
	got, err := ScanDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.SourceSHA256) != 64 {
		t.Fatal("missing digest")
	}
	again, err := ScanDir(dir)
	if err != nil || again.SourceSHA256 != got.SourceSHA256 {
		t.Fatal("digest changed", err)
	}
	writeScanFile(t, dir, "go.sum", "new contents")
	changed, err := ScanDir(dir)
	if err != nil || changed.SourceSHA256 == got.SourceSHA256 {
		t.Fatal("digest unchanged after edit", err)
	}
	want := Scan(source)
	want.SourceSHA256 = got.SourceSHA256
	want.Skipped = []string{".git", "web/node_modules"}
	if got.Status != Block || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestScanDirRejectsIncompleteRead(t *testing.T) {
	for _, tc := range []struct{ name, data string }{
		{"binary.node", "\x00"},
		{"invalid.js", "\xff"},
		{"README.md", "#!/bin/sh\n"},
		{"cli.js", "#!/bin/sh\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeScanFile(t, dir, "ok.go", "package ok")
			writeScanFile(t, dir, tc.name, tc.data)
			if report, err := ScanDir(dir); err == nil || report.Files != 0 {
				t.Fatalf("partial scan returned %+v, %v", report, err)
			}
		})
	}
	t.Run("executable", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("no Unix execute bit")
		}
		dir := t.TempDir()
		name := writeScanFile(t, dir, "script", "echo")
		if err := os.Chmod(name, 0755); err != nil {
			t.Fatal(err)
		}
		if _, err := ScanDir(dir); err == nil {
			t.Fatal("accepted unknown executable")
		}
	})
	dir := t.TempDir()
	name := writeScanFile(t, dir, "node_modules/x.js", "ignored")
	for _, bad := range []string{"", dir, name, filepath.Join(dir, "absent")} {
		if _, err := ScanDir(bad); err == nil {
			t.Fatalf("accepted empty or invalid package directory %q", bad)
		}
	}
}

func TestScanDirRejectsLinks(t *testing.T) {
	for _, name := range []string{"root", "node_modules", "pkg/link.ts"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			target := t.TempDir()
			file := writeScanFile(t, target, "index.ts", "export const x = 1")
			if name == "pkg/link.ts" {
				target = file
			}
			writeScanFile(t, dir, "pkg/index.js", "")
			link := filepath.Join(dir, name)
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if name == "root" {
				dir = link + string(filepath.Separator)
			}
			if _, err := ScanDir(dir); err == nil {
				t.Fatal("accepted symlink")
			}
		})
	}
}

func TestScanDirSocket(t *testing.T) {
	dir := t.TempDir()
	socket, err := net.Listen("unix", filepath.Join(dir, "sock"))
	if err != nil {
		t.Skipf("Unix socket unavailable: %v", err)
	}
	defer socket.Close()
	writeScanFile(t, dir, "index.js", "")
	if _, err := ScanDir(dir); err == nil {
		t.Fatal("accepted socket")
	}
}

func TestScanDirBounds(t *testing.T) {
	t.Run("depth", func(t *testing.T) {
		dir := t.TempDir()
		writeScanFile(t, dir, strings.Repeat("a/", maxDepth+1)+"index.js", "")
		if _, err := ScanDir(dir); err == nil {
			t.Fatal("exceeded depth limit")
		}
	})
	t.Run("file size", func(t *testing.T) {
		dir := t.TempDir()
		file := writeScanFile(t, dir, "large.js", "")
		if err := os.Truncate(file, maxPackageFile+1); err != nil {
			t.Fatal(err)
		}
		if _, err := ScanDir(dir); err == nil || !strings.Contains(err.Error(), "MiB") {
			t.Fatalf("expected size error, got %v", err)
		}
	})
	// Exercise the last entry of each budget without creating thousands of files.
	dir := t.TempDir()
	writeScanFile(t, dir, "x.js", "x")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []string{"total", "entries", "files"} {
		t.Run(limit, func(t *testing.T) {
			s := directoryScan{root: root, files: make(map[string]string)}
			switch limit {
			case "total":
				s.total = maxPackageBytes
			case "entries":
				s.entries = maxEntries
			case "files":
				for i := range maxPackageFiles {
					s.files[string(rune(i))] = ""
				}
			}
			if err := s.walk(".", info, 0); err == nil {
				t.Fatal("exceeded package limit")
			}
		})
	}
}
