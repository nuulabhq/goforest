package main

import (
	"fmt"
	"go/format"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

func addProjectCommands(root *cobra.Command) {
	for _, spec := range []struct{ usage, description string }{
		{"commands [name] [args...]", "List and run commands registered in your application"},
		{"migrate [up|status|dry-run|rollback]", "Inspect or run the project's migrations"},
		{"rollback [steps]", "Undo the most recently applied migrations"},
		{"seed", "Insert sample records without duplicating them"},
		{"queue [work|push] [flags]", "Run a job worker or enqueue a job"},
		{"schedule run [flags]", "Run a registered command once or on an interval"},
	} {
		root.AddCommand(&cobra.Command{
			Use: spec.usage, Short: spec.description,
			DisableFlagParsing: true,
			RunE: func(cmd *cobra.Command, args []string) error {
				if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
					return cmd.Help()
				}
				cmd.SilenceUsage, cmd.SilenceErrors = true, true
				return executeProject(cmd, append([]string{cmd.Name()}, args...))
			},
		})
	}
}

func requireConsole(readFile func(string) ([]byte, error)) error {
	main, err := readFile("main.go")
	if err != nil || !strings.Contains(string(main), "runConsole(") {
		return fmt.Errorf("run this from the root of an HTTP application generated with the current Forest CLI")
	}
	return nil
}

// Execute the application's own code so commands use its registered jobs and
// migrations. Build first so the CLI can signal the actual worker on shutdown.
func executeProject(cmd *cobra.Command, args []string) error {
	if err := checkManagedPlugins("."); err != nil {
		return err
	}
	if err := requireConsole(os.ReadFile); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "forest-command-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	bin := filepath.Join(dir, "app")
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, ".")
	build.Stdout, build.Stderr = cmd.OutOrStdout(), cmd.ErrOrStderr()
	if err := build.Run(); err != nil {
		return fmt.Errorf("build project: %w", err)
	}
	app := exec.CommandContext(ctx, bin, args...)
	app.Stdin, app.Stdout, app.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
	app.Cancel = func() error { return app.Process.Signal(os.Interrupt) }
	app.WaitDelay = 10 * time.Second
	if err := app.Run(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("%s: %w", args[0], err)
	}
	return nil
}

var commandName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

func commandFiles(name string, readFile func(string) ([]byte, error)) (map[string]string, error) {
	if err := requireConsole(readFile); err != nil {
		return nil, err
	}
	if !commandName.MatchString(name) || name == "list" || name == "help" || name == "greet" {
		return nil, fmt.Errorf("choose a unique command name beginning with a lowercase letter, followed by letters, digits or hyphens")
	}
	src := fmt.Sprintf(`package main

import (
    "context"
    "flag"
    "fmt"
    "io"
)

func init() {
    registerCommand(%[1]q, "Run %[1]s", func(ctx context.Context, args []string, out io.Writer) error {
        flags := flag.NewFlagSet(%[1]q, flag.ContinueOnError)
        flags.SetOutput(out)
        name := flags.String("name", "Timber", "name for this run")
        if err := flags.Parse(args); err != nil {
            return err
        }
        if flags.NArg() != 0 {
            return fmt.Errorf("usage: commands %[1]s [--name Timber]")
        }
        if err := ctx.Err(); err != nil {
            return err
        }
        _, err := fmt.Fprintln(out, "%[1]s:", *name)
        return err
    })
}
`, name)
	formatted, err := format.Source([]byte(src))
	if err != nil {
		return nil, err
	}
	return map[string]string{commandFilename(name): string(formatted)}, nil
}

func commandFilename(name string) string {
	return "command_" + name + "_cmd.go"
}
