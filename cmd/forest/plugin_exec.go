package main

import (
	"context"
	"errors"
	"fmt"
	"go/version"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/plugin/registry"
	"github.com/nuulabhq/goforest/plugin/security"
	"golang.org/x/mod/modfile"
)

// Only run trusted tests. A private snapshot and a small environment prevent
// accidental inputs and credential forwarding. Native code still has the
// caller's OS privileges, including access to files and the network.
func testPlugin(ctx context.Context, b registry.Bundle, forestDir string) error {
	return testPluginWithImage(ctx, b, forestDir, "")
}

func testPluginWithImage(ctx context.Context, b registry.Bundle, forestDir, image string) error {
	if err := b.Verify(); err != nil {
		return err
	}
	if err := security.Scan(b.Files).Enforce(false); err != nil {
		return err
	}
	if b.Files["go.mod"] == "" {
		return errors.New("run plugin tests on a standalone plugin with go.mod")
	}
	tmp, err := os.MkdirTemp("", "forest-plugin-test-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	root, err := filepath.Abs(tmp)
	if err != nil {
		return err
	}
	// Go matches workspace paths against the compiler's working directory.
	// System temp directories may be symlinks, for example /var on macOS.
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	src := filepath.Join(root, "src")
	if err := writeStarter(src, b.Files, true); err != nil {
		return err
	}
	bin := filepath.Join(root, "plugin.test")
	if runtime.GOOS == "windows" && image == "" {
		bin += ".exe"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	// Compile separately so the test process never inherits the compiler's
	// PATH, home, module cache settings or any other operator environment.
	build := localCommand(ctx, src, "", "go", "test", "-c", "-o", bin, "-mod=readonly", "-buildvcs=false", "-trimpath", ".")
	build.Env = append(build.Env, "GOENV=off", "GOTOOLCHAIN=local", "GOPROXY=off",
		"GOSUMDB=off", "GOVCS=*:off", "GOTELEMETRY=off", "CGO_ENABLED=0")
	// Windows Go needs LocalAppData to derive this path. Pass the cache
	// directory to the compiler without exposing the rest of the profile.
	if runtime.GOOS == "windows" && os.Getenv("GOCACHE") == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			cache = root
		}
		build.Env = append(build.Env, "GOCACHE="+filepath.Join(cache, "go-build"))
	}
	if forestDir != "" {
		work, err := pluginTestWorkspace(root, b.Files["go.mod"], forestDir)
		if err != nil {
			return err
		}
		build.Env = append(build.Env, "GOWORK="+work)
	}
	var sandbox pluginSandbox
	if image != "" {
		sandbox, err = openPluginSandbox(ctx, root, image)
		if err != nil {
			return err
		}
		build.Env = append(build.Env, "GOOS=linux", "GOARCH="+sandbox.arch)
	}
	if err := runPluginCommand(ctx, build, "offline plugin build"); err != nil {
		return err
	}
	if _, err := os.Stat(bin); errors.Is(err, os.ErrNotExist) {
		return errors.New("plugin has no Go tests for this platform")
	} else if err != nil {
		return err
	}
	if image != "" {
		return sandbox.run(ctx, src, bin)
	}
	test := exec.CommandContext(ctx, bin, "-test.timeout=2m")
	test.Dir = src
	test.Env = []string{"HOME=" + root, "USERPROFILE=" + root, "TMPDIR=" + root, "TEMP=" + root, "TMP=" + root}
	if runtime.GOOS == "windows" {
		test.Env = append(test.Env, "SYSTEMROOT="+os.Getenv("SYSTEMROOT"))
	}
	cancelChildGroup(test)
	test.WaitDelay = 2 * time.Second
	return runPluginCommand(ctx, test, "plugin tests")
}

// Only the operator can choose a local SDK. Never restore an author's
// replacement or discover a surrounding workspace. Use the SDK's own module
// requirements and checksums without rewriting the plugin's module files.
func pluginTestWorkspace(root, module, forestDir string) (string, error) {
	sdk, err := pluginSDKRoot(forestDir)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(sdk, "go.mod"))
	if err != nil {
		return "", err
	}
	goVersion := "1.26.0"
	var forestVersion string
	for i, raw := range [][]byte{[]byte(module), data} {
		mod, err := modfile.ParseLax("go.mod", raw, nil)
		if err != nil {
			return "", err
		}
		if i == 0 {
			for _, r := range mod.Require {
				if r.Mod.Path == frameworkPath {
					forestVersion = r.Mod.Version
				}
			}
		}
		if mod.Go != nil && version.Compare("go"+mod.Go.Version, "go"+goVersion) > 0 {
			goVersion = mod.Go.Version
		}
	}
	work := filepath.Join(root, "go.work")
	text := fmt.Sprintf("go %s\nuse (\n ./src\n %q\n)\n", goVersion, filepath.ToSlash(sdk))
	// The Go module loader may read metadata for the requested version
	// even with both modules in use. The checkout must work offline before
	// the tag exists, without relying on a previous download.
	if forestVersion != "" {
		text += fmt.Sprintf("replace %s %s => %q\n", frameworkPath, forestVersion, filepath.ToSlash(sdk))
	}
	return work, os.WriteFile(work, []byte(text), 0600)
}

func runPluginCommand(ctx context.Context, cmd *exec.Cmd, phase string) error {
	var log boundedLog
	cmd.Stdout, cmd.Stderr = &log, &log
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%s failed: %w, output %q", phase, err, strings.TrimSpace(log.buf.String()))
	}
	return nil
}
