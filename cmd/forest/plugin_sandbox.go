package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var localPluginImage = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type pluginSandbox struct {
	root, host, image, arch string
}

func openPluginSandbox(ctx context.Context, root, image string) (pluginSandbox, error) {
	s := pluginSandbox{root: root, image: image, host: os.Getenv("DOCKER_HOST")}
	if !localPluginImage.MatchString(image) {
		return s, errors.New("--sandbox-image needs a local sha256: image ID with 64 lowercase hex digits")
	}
	// Docker parses --mount as CSV. Reject ambiguous temporary paths.
	if strings.ContainsAny(root, ",\"\r\n") {
		return s, errors.New("choose a temporary directory without CSV delimiters for container tests")
	}
	if s.host == "" || os.Getenv("DOCKER_CONTEXT") != "" {
		cmd := localCommand(ctx, root, "", "docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
		for _, key := range []string{"DOCKER_CONTEXT", "DOCKER_CONFIG"} {
			if value := os.Getenv(key); value != "" {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
		}
		out, err := cmd.Output()
		if err != nil {
			return s, errors.New("cannot determine local Docker socket for sandboxed plugin tests")
		}
		s.host = strings.TrimSpace(string(out))
	}
	if !strings.HasPrefix(s.host, "unix:///") && !strings.HasPrefix(s.host, "npipe:////./pipe/") {
		return s, errors.New("plugin tests require a local Docker socket or named pipe")
	}
	// Docker can inject proxy credentials from the operator's config. Only
	// use that config to resolve the endpoint, then start with an empty one.
	if err := os.Mkdir(filepath.Join(root, "docker"), 0700); err != nil {
		return s, err
	}
	var info []struct {
		ID, OS, Architecture string
		Config               struct{ Volumes map[string]any }
	}
	var out boundedLog
	inspect := s.command(ctx, "image", "inspect", image)
	inspect.Stdout = &out
	if inspect.Run() != nil || out.truncated || json.Unmarshal(out.buf.Bytes(), &info) != nil ||
		len(info) != 1 || info[0].ID != image || info[0].OS != "linux" || info[0].Architecture == "" || len(info[0].Config.Volumes) != 0 {
		return s, errors.New("expected a trusted, locally available Linux image without declared volumes")
	}
	s.arch = info[0].Architecture
	return s, nil
}

func (s pluginSandbox) command(ctx context.Context, args ...string) *exec.Cmd {
	opts := []string{"--host", s.host, "--config", filepath.Join(s.root, "docker")}
	return localCommand(ctx, s.root, "", "docker", append(opts, args...)...)
}

func (s pluginSandbox) run(ctx context.Context, src, bin string) error {
	cid := filepath.Join(s.root, "container-id")
	cmd := s.command(ctx, "run", "--pull=never", "--rm", "--cidfile", cid,
		"--network=none", "--ipc=none", "--read-only", "--user=65534:65534", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--pids-limit=64", "--cpus=1", "--memory=256m",
		"--memory-swap=256m", "--ulimit=core=0", "--log-driver=none", "--no-healthcheck",
		"--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=32m,mode=1777", "--env=HOME=/tmp", "--env=TMPDIR=/tmp",
		"--mount=type=bind,src="+src+",dst=/plugin,readonly",
		"--mount=type=bind,src="+bin+",dst=/plugin.test,readonly",
		"--workdir=/plugin", "--entrypoint=/plugin.test", s.image, "-test.timeout=2m")
	err := runPluginCommand(ctx, cmd, "sandboxed plugin tests")
	// A disconnected client may leave the container running despite --rm.
	// Only remove the exact ID recorded outside the container's mounts.
	if err != nil {
		if id, readErr := os.ReadFile(cid); readErr == nil && localPluginImage.MatchString("sha256:"+string(id)) {
			cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = s.command(cleanup, "rm", "--force", string(id)).Run()
		}
	}
	return err
}
