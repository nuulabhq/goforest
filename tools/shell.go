// Package tools provides shell/command execution tools for agents.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// ShellConfig configures shell tool behavior.
type ShellConfig struct {
	// AllowedCommands restricts which commands can be run (empty = all allowed).
	AllowedCommands []string
	// BlockedCommands prevents specific commands from running.
	BlockedCommands []string
	// WorkingDir sets the working directory for commands.
	WorkingDir string
	// Timeout limits command execution time.
	Timeout time.Duration
	// MaxOutputSize limits output size in bytes.
	MaxOutputSize int
	// EnvAllow lists the environment variables commands and get_env may see.
	// Nil means DefaultEnvAllow. Commands never inherit the rest of the
	// process environment (API keys, tokens, database URLs) unless InheritEnv is set.
	EnvAllow []string
	// InheritEnv passes the full process environment to commands and get_env.
	// Only enable it when no secrets live in the environment.
	InheritEnv bool
}

// DefaultEnvAllow is the environment a command sees by default: enough to
// find executables and behave normally, and nothing that carries credentials.
var DefaultEnvAllow = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "TMPDIR", "TZ"}

// commandEnv returns the environment for a command under config.
func commandEnv(config ShellConfig) []string {
	if config.InheritEnv {
		return os.Environ()
	}
	allow := config.EnvAllow
	if allow == nil {
		allow = DefaultEnvAllow
	}
	env := make([]string, 0, len(allow))
	for _, name := range allow {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

func envAllowed(config ShellConfig, name string) bool {
	if config.InheritEnv {
		return true
	}
	allow := config.EnvAllow
	if allow == nil {
		allow = DefaultEnvAllow
	}
	for _, a := range allow {
		if a == name {
			return true
		}
	}
	return false
}

// DefaultShellConfig returns safe defaults.
func DefaultShellConfig() ShellConfig {
	return ShellConfig{
		BlockedCommands: []string{"rm", "sudo", "chmod", "chown", "mkfs", "dd", "shutdown", "reboot"},
		Timeout:         30 * time.Second,
		MaxOutputSize:   1024 * 1024, // 1MB
	}
}

// ShellToolkit returns tools for command execution.
func ShellToolkit(config ShellConfig) *Toolkit {
	return &Toolkit{
		Name:        "shell",
		Description: "Tools for executing shell commands",
		Tools: []*Tool{
			runCommandTool(config),
			whichTool(),
			envTool(config),
		},
	}
}

func runCommandTool(config ShellConfig) *Tool {
	return Build("run_command").
		Description("Execute a shell command and return its output").
		Param("command", "string", "The command to execute").
		OptionalParam("args", "array", "Command arguments").
		OptionalParam("working_dir", "string", "Working directory").
		Handler(func(ctx context.Context, input string) (string, error) {
			var params struct {
				Command    string   `json:"command"`
				Args       []string `json:"args"`
				WorkingDir string   `json:"working_dir"`
			}
			trimmed := strings.TrimSpace(input)
			if strings.HasPrefix(trimmed, "{") {
				if err := json.Unmarshal([]byte(trimmed), &params); err != nil {
					return "", fmt.Errorf("invalid input: %w", err)
				}
			} else {
				// Plain command string
				params.Command = input
			}

			// The command string is split respecting quotes; explicit args are
			// appended verbatim (each one is a single argv entry, never
			// re-split or interpreted by a shell).
			cmdParts := splitCommandArgs(params.Command)
			if len(cmdParts) == 0 {
				return "", fmt.Errorf("empty command")
			}
			cmdName := cmdParts[0]
			cmdArgs := append(append([]string{}, cmdParts[1:]...), params.Args...)

			if err := validateShellCommand(cmdName, cmdArgs, config); err != nil {
				return "", err
			}

			// Set timeout
			timeout := config.Timeout
			if timeout == 0 {
				timeout = 30 * time.Second
			}
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()

			// Build command
			cmd := exec.CommandContext(ctx, cmdName, cmdArgs...)
			cmd.Env = commandEnv(config)

			// Set working directory
			dir, err := resolveCommandDir(params.WorkingDir, config.WorkingDir)
			if err != nil {
				return "", err
			}
			cmd.Dir = dir

			// Capture output
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr

			err = cmd.Run()

			// Build result
			result := map[string]any{
				"stdout":    limitString(stdout.String(), config.MaxOutputSize),
				"stderr":    limitString(stderr.String(), config.MaxOutputSize),
				"exit_code": 0,
			}

			if err != nil {
				if exitErr, ok := err.(*exec.ExitError); ok {
					result["exit_code"] = exitErr.ExitCode()
				} else {
					return "", fmt.Errorf("command execution failed: %w", err)
				}
			}

			out, _ := json.MarshalIndent(result, "", "  ")
			return string(out), nil
		}).
		Create()
}

// resolveCommandDir picks the directory a command runs in. A relative
// requested dir is resolved against the configured WorkingDir. When a
// WorkingDir is configured, the requested dir must stay inside it (symlinks
// are resolved), so the model cannot escape the sandbox root.
func resolveCommandDir(requested, base string) (string, error) {
	if requested == "" {
		return base, nil
	}
	dir := requested
	if !filepath.IsAbs(dir) && base != "" {
		dir = filepath.Join(base, dir)
	}
	if base != "" {
		if err := newPathValidator([]string{base}).validate(dir); err != nil {
			return "", fmt.Errorf("working_dir %q is outside the configured working directory", requested)
		}
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("working_dir %q: %w", requested, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("working_dir %q is not a directory", requested)
	}
	return dir, nil
}

func limitString(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "\n... (output truncated)"
}

// validateShellCommand validates the executable and wrapper arguments against
// BlockedCommands and AllowedCommands, normalizing paths like /bin/rm or ./rm.
func validateShellCommand(cmdName string, args []string, config ShellConfig) error {
	baseCmd := filepath.Base(strings.TrimSpace(cmdName))

	isBlocked := func(name string) bool {
		b := filepath.Base(strings.TrimSpace(name))
		for _, blocked := range config.BlockedCommands {
			if name == blocked || b == blocked {
				return true
			}
		}
		return false
	}

	if isBlocked(cmdName) {
		return fmt.Errorf("command '%s' is blocked for security reasons", baseCmd)
	}

	isExplicitlyAllowed := func(name string) bool {
		b := filepath.Base(strings.TrimSpace(name))
		for _, allowed := range config.AllowedCommands {
			if name == allowed || b == allowed {
				return true
			}
		}
		return false
	}

	if len(config.AllowedCommands) > 0 && !isExplicitlyAllowed(cmdName) {
		return fmt.Errorf("command '%s' is not in the allowed list", baseCmd)
	}

	// Prevent bypassing BlockedCommands via shell interpreters or command wrappers.
	if len(config.BlockedCommands) > 0 {
		switch baseCmd {
		case "sh", "bash", "zsh", "dash", "ksh", "csh", "tcsh", "fish":
			if !isExplicitlyAllowed(cmdName) {
				return fmt.Errorf("shell wrapper '%s' is blocked when command restrictions are active", baseCmd)
			}
			// Even if explicitly allowed, scan embedded commands for blocked names.
			for _, arg := range args {
				for _, tok := range splitCommandArgs(arg) {
					for _, sub := range strings.FieldsFunc(tok, func(r rune) bool {
						return r == ';' || r == '|' || r == '&'
					}) {
						if isBlocked(sub) {
							return fmt.Errorf("command '%s' is blocked for security reasons", filepath.Base(sub))
						}
					}
				}
			}
		case "env", "nohup", "nice", "time", "xargs":
			for _, arg := range args {
				if strings.HasPrefix(arg, "-") || strings.Contains(arg, "=") {
					continue
				}
				if isBlocked(arg) {
					return fmt.Errorf("command '%s' is blocked for security reasons", filepath.Base(arg))
				}
				if len(config.AllowedCommands) > 0 && !isExplicitlyAllowed(arg) {
					return fmt.Errorf("command '%s' is not in the allowed list", filepath.Base(arg))
				}
				break
			}
		}
	}

	return nil
}

// splitCommandArgs splits a command string on whitespace while preserving quoted segments.
func splitCommandArgs(input string) []string {
	var args []string
	var current strings.Builder
	var quote rune
	escaped := false
	hasToken := false

	for _, r := range input {
		if escaped {
			current.WriteRune(r)
			escaped = false
			hasToken = true
			continue
		}

		if r == '\\' && quote != '\'' {
			escaped = true
			hasToken = true
			continue
		}

		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				current.WriteRune(r)
			}
			hasToken = true
			continue
		}

		if r == '\'' || r == '"' {
			quote = r
			hasToken = true
			continue
		}

		if unicode.IsSpace(r) {
			if hasToken {
				args = append(args, current.String())
				current.Reset()
				hasToken = false
			}
			continue
		}

		current.WriteRune(r)
		hasToken = true
	}

	if hasToken {
		args = append(args, current.String())
	}

	return args
}

func whichTool() *Tool {
	return Build("which").
		Description("Find the path of an executable").
		Param("command", "string", "Command name to locate").
		Handler(func(ctx context.Context, input string) (string, error) {
			var params struct {
				Command string `json:"command"`
			}
			if err := json.Unmarshal([]byte(input), &params); err != nil {
				params.Command = input
			}

			path, err := exec.LookPath(params.Command)
			if err != nil {
				return "", fmt.Errorf("command not found: %s", params.Command)
			}

			return path, nil
		}).
		Create()
}

func envTool(config ShellConfig) *Tool {
	return Build("get_env").
		Description("Get the value of an allowed environment variable").
		Param("name", "string", "Environment variable name").
		Handler(func(ctx context.Context, input string) (string, error) {
			var params struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal([]byte(input), &params); err != nil {
				params.Name = input
			}
			params.Name = strings.TrimSpace(params.Name)
			// Allow-list, not deny-list: names like DATABASE_URL or AWS_* carry
			// credentials without matching any "secret"-looking word.
			if !envAllowed(config, params.Name) {
				return "", fmt.Errorf("environment variable %q is not on the allow-list", params.Name)
			}
			v, ok := os.LookupEnv(params.Name)
			if !ok {
				return "", fmt.Errorf("environment variable not set: %s", params.Name)
			}
			return v, nil
		}).
		Create()
}

// GitToolkit returns tools for Git operations.
func GitToolkit(repoPath string) *Toolkit {
	return &Toolkit{
		Name:        "git",
		Description: "Tools for Git version control operations",
		Tools: []*Tool{
			gitStatusTool(repoPath),
			gitLogTool(repoPath),
			gitDiffTool(repoPath),
			gitBranchTool(repoPath),
		},
	}
}

func gitStatusTool(repoPath string) *Tool {
	return Build("git_status").
		Description("Get the current Git status").
		Handler(func(ctx context.Context, input string) (string, error) {
			cmd := exec.CommandContext(ctx, "git", "status", "--porcelain")
			cmd.Dir = repoPath
			out, err := cmd.Output()
			if err != nil {
				return "", fmt.Errorf("git status failed: %w", err)
			}
			if len(out) == 0 {
				return "Working directory clean", nil
			}
			return string(out), nil
		}).
		Create()
}

func gitLogTool(repoPath string) *Tool {
	return Build("git_log").
		Description("Get recent Git commits").
		OptionalParam("count", "integer", "Number of commits to show (default: 10)").
		Handler(func(ctx context.Context, input string) (string, error) {
			var params struct {
				Count int `json:"count"`
			}
			json.Unmarshal([]byte(input), &params)
			if params.Count == 0 {
				params.Count = 10
			}

			cmd := exec.CommandContext(ctx, "git", "log",
				fmt.Sprintf("-n%d", params.Count),
				"--oneline",
				"--decorate")
			cmd.Dir = repoPath
			out, err := cmd.Output()
			if err != nil {
				return "", fmt.Errorf("git log failed: %w", err)
			}
			return string(out), nil
		}).
		Create()
}

func gitDiffTool(repoPath string) *Tool {
	return Build("git_diff").
		Description("Show Git diff").
		OptionalParam("file", "string", "Specific file to diff").
		OptionalParam("staged", "boolean", "Show staged changes").
		Handler(func(ctx context.Context, input string) (string, error) {
			var params struct {
				File   string `json:"file"`
				Staged bool   `json:"staged"`
			}
			json.Unmarshal([]byte(input), &params)

			args := []string{"diff"}
			if params.Staged {
				args = append(args, "--staged")
			}
			if params.File != "" {
				args = append(args, "--", params.File)
			}

			cmd := exec.CommandContext(ctx, "git", args...)
			cmd.Dir = repoPath
			out, err := cmd.Output()
			if err != nil {
				return "", fmt.Errorf("git diff failed: %w", err)
			}
			if len(out) == 0 {
				return "No changes", nil
			}
			return string(out), nil
		}).
		Create()
}

func gitBranchTool(repoPath string) *Tool {
	return Build("git_branch").
		Description("List Git branches").
		Handler(func(ctx context.Context, input string) (string, error) {
			cmd := exec.CommandContext(ctx, "git", "branch", "-a")
			cmd.Dir = repoPath
			out, err := cmd.Output()
			if err != nil {
				return "", fmt.Errorf("git branch failed: %w", err)
			}
			return string(out), nil
		}).
		Create()
}
