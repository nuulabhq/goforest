package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/nuulabhq/goforest/version"
)

/* ───────────────────────── forest info (nest info / artisan about) ───────────────────────── */

func newInfoCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "Display Forest project, Go runtime, and environment summary",
		RunE: func(cmd *cobra.Command, _ []string) error {
			info := version.Get()
			cwd, _ := os.Getwd()
			modPath := "(no go.mod found)"
			if raw, err := os.ReadFile(filepath.Join(cwd, "go.mod")); err == nil {
				for _, line := range strings.Split(string(raw), "\n") {
					if strings.HasPrefix(strings.TrimSpace(line), "module ") {
						modPath = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "module "))
						break
					}
				}
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "🌲 Forest Framework Info\n")
			fmt.Fprintf(out, "  Forest Version : %s (%s)\n", info.Version, info.Release)
			fmt.Fprintf(out, "  Go Runtime     : %s (%s/%s)\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
			fmt.Fprintf(out, "  Module         : %s\n", modPath)
			fmt.Fprintf(out, "  Working Dir    : %s\n", cwd)
			return nil
		},
	}
}

/* ───────────────────────── forest routes (artisan route:list) ───────────────────────── */

type discoveredRoute struct {
	Method string
	Path   string
	File   string
	Line   int
}

func newRoutesCmd() *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:   "routes",
		Short: "Inspect and print HTTP routes defined in Go controllers (artisan route:list)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			routes, err := scanProjectRoutes(dir)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(routes) == 0 {
				fmt.Fprintln(out, "No Forest routes found.")
				return nil
			}
			fmt.Fprintf(out, "%-8s %-36s %s\n", "METHOD", "PATH", "SOURCE")
			fmt.Fprintln(out, strings.Repeat("-", 76))
			for _, rt := range routes {
				fmt.Fprintf(out, "%-8s %-36s %s:%d\n", rt.Method, rt.Path, rt.File, rt.Line)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&dir, "dir", "d", ".", "Directory to scan for Forest controllers")
	return cmd
}

func scanProjectRoutes(rootDir string) ([]discoveredRoute, error) {
	httpMethods := map[string]bool{
		"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true, "HEAD": true,
	}
	fset := token.NewFileSet()
	var routes []discoveredRoute

	err := filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" || name == "reference" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(rootDir, p)
		if err != nil {
			rel = p
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !httpMethods[sel.Sel.Name] || len(call.Args) < 2 {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			routePath := strings.Trim(lit.Value, "`\"")
			pos := fset.Position(call.Pos())
			routes = append(routes, discoveredRoute{
				Method: sel.Sel.Name,
				Path:   routePath,
				File:   filepath.ToSlash(rel),
				Line:   pos.Line,
			})
			return true
		})
		return nil
	})
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Path != routes[j].Path {
			return routes[i].Path < routes[j].Path
		}
		return routes[i].Method < routes[j].Method
	})
	return routes, err
}

/* ───────────────────────── forest dev (Pure-Go Live Reload Watcher) ───────────────────────── */

func newDevCmd() *cobra.Command {
	var (
		target   string
		watchDir string
		interval time.Duration
		extsRaw  string
	)
	cmd := &cobra.Command{
		Use:   "dev",
		Short: "Run your Forest app with pure-Go automatic rebuild & live reload",
		RunE: func(cmd *cobra.Command, extraArgs []string) error {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			exts := make(map[string]bool)
			for _, e := range strings.Split(extsRaw, ",") {
				e = strings.TrimSpace(e)
				if e != "" {
					if !strings.HasPrefix(e, ".") {
						e = "." + e
					}
					exts[strings.ToLower(e)] = true
				}
			}

			binPath := filepath.Join(os.TempDir(), fmt.Sprintf("forest-dev-%d", os.Getpid()))
			defer os.Remove(binPath)

			var child *exec.Cmd
			stopChild := func() {
				if child != nil && child.Process != nil {
					_ = child.Process.Signal(os.Interrupt)
					done := make(chan struct{})
					go func(c *exec.Cmd) { _ = c.Wait(); close(done) }(child)
					select {
					case <-done:
					case <-time.After(2 * time.Second):
						_ = child.Process.Kill()
						<-done
					}
					child = nil
				}
			}
			defer stopChild()

			rebuildAndRun := func() {
				stopChild()
				fmt.Fprintf(cmd.OutOrStdout(), "🌲 [forest dev] building %s...\n", target)
				buildCmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, target)
				buildCmd.Stdout = os.Stdout
				buildCmd.Stderr = os.Stderr
				if err := buildCmd.Run(); err != nil {
					fmt.Fprintf(os.Stderr, "🌲 [forest dev] build failed: %v\n", err)
					return
				}
				fmt.Fprintf(cmd.OutOrStdout(), "🌲 [forest dev] starting server...\n")
				c := exec.Command(binPath, extraArgs...)
				c.Stdout = os.Stdout
				c.Stderr = os.Stderr
				c.Env = os.Environ()
				if err := c.Start(); err != nil {
					fmt.Fprintf(os.Stderr, "🌲 [forest dev] start failed: %v\n", err)
					return
				}
				child = c
			}

			lastHash, _ := scanTreeFingerprint(watchDir, exts)
			rebuildAndRun()

			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					fmt.Fprintln(cmd.OutOrStdout(), "\n🌲 [forest dev] shutting down...")
					return nil
				case <-ticker.C:
					curHash, err := scanTreeFingerprint(watchDir, exts)
					if err == nil && curHash != lastHash {
						lastHash = curHash
						fmt.Fprintln(cmd.OutOrStdout(), "🌲 [forest dev] change detected, reloading...")
						rebuildAndRun()
					}
				}
			}
		},
	}
	cmd.Flags().StringVar(&target, "target", ".", "Main package to build and run")
	cmd.Flags().StringVar(&watchDir, "watch", ".", "Root directory to watch for file changes")
	cmd.Flags().DurationVar(&interval, "interval", 400*time.Millisecond, "Polling interval for file edits")
	cmd.Flags().StringVar(&extsRaw, "ext", ".go,.html,.yaml,.yml,.json,.env", "Comma-separated file extensions to watch")
	return cmd
}

func scanTreeFingerprint(root string, exts map[string]bool) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" || name == "reference" || name == ".forest" {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		if len(exts) > 0 && !exts[ext] {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		fmt.Fprintf(h, "%s:%d:%d\n", p, info.Size(), info.ModTime().UnixNano())
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

/* ───────────────────────── forest test ───────────────────────── */

func newTestCmd() *cobra.Command {
	var (
		race    bool
		verbose bool
		e2eOnly bool
	)
	cmd := &cobra.Command{
		Use:   "test [packages...]",
		Short: "Run Forest unit and E2E tests (wraps go test)",
		RunE: func(_ *cobra.Command, args []string) error {
			goArgs := []string{"test"}
			if race {
				goArgs = append(goArgs, "-race")
			}
			if verbose {
				goArgs = append(goArgs, "-v")
			}
			if e2eOnly {
				goArgs = append(goArgs, "-run", "E2E")
			}
			if len(args) == 0 {
				goArgs = append(goArgs, "./...")
			} else {
				goArgs = append(goArgs, args...)
			}
			c := exec.Command("go", goArgs...)
			c.Stdout = os.Stdout
			c.Stderr = os.Stderr
			return c.Run()
		},
	}
	cmd.Flags().BoolVar(&race, "race", true, "Enable Go race detector")
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Verbose test output")
	cmd.Flags().BoolVar(&e2eOnly, "e2e", false, "Run only E2E tests (-run E2E)")
	return cmd
}
