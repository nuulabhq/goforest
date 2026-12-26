package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"unicode/utf8"

	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/blueprint/generate"
	"github.com/nuulabhq/goforest/cmd/forest/internal/builder"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func newSDKCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "sdk", Short: "Inspect, compare and synchronize typed clients"}
	for _, action := range []string{"inspect", "diff", "validate"} {
		f := &blueprintFlags{}
		var model string
		sub := &cobra.Command{Use: action, Short: map[string]string{"inspect": "Describe the public wire contract", "diff": "Report breaking changes since generation", "validate": "Fail on generated client drift or blockers"}[action], Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			d, err := loadBP(f.file)
			if err != nil {
				return err
			}
			if action == "inspect" {
				c, err := builder.InspectSDK(d, model)
				if err != nil {
					return err
				}
				return bpPrint(cmd, f.json, c)
			}
			status, err := builder.SDKStatus(f.config(), d)
			if err != nil {
				return err
			}
			if err = bpPrint(cmd, f.json, status); err != nil {
				return err
			}
			if action == "validate" && !status.Current {
				return errors.New("clients out of date, review forest sdk sync --dry-run")
			}
			return nil
		}}
		f.bind(sub)
		if action == "inspect" {
			sub.Flags().StringVar(&model, "model", "", "Limit output to one model")
		} else {
			sub.Flags().StringVar(&f.forestDir, "forest-dir", "", "Trusted Forest checkout")
		}
		cmd.AddCommand(sub)
	}
	sync := newBlueprintBuildCmd("sdk")
	sync.Use = "sync"
	sync.Short = "Rebuild the blueprint with its current and requested SDK targets"
	cmd.AddCommand(sync, newSDKAuthCmd(), &cobra.Command{Use: "password-hash", Short: "Read a password from a hidden prompt or stdin and print its hash for local SDK login", Args: cobra.NoArgs, SilenceErrors: true, SilenceUsage: true, RunE: func(cmd *cobra.Command, _ []string) error {
		in := cmd.InOrStdin()
		var data []byte
		if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
			fmt.Fprint(cmd.ErrOrStderr(), "Development password ")
			secret, err := term.ReadPassword(int(f.Fd()))
			fmt.Fprintln(cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			data = secret
		} else {
			scanner := bufio.NewScanner(in)
			if !scanner.Scan() {
				return errors.New("provide the password on stdin")
			}
			data = scanner.Bytes()
		}
		defer clear(data)
		if !utf8.Valid(data) || utf8.RuneCount(data) < 15 || utf8.RuneCount(data) > 1024 {
			return errors.New("choose a development password between 15 and 1024 characters")
		}
		hash, err := auth.HashPassword(string(data))
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), hash)
		return err
	}})
	return cmd
}

type sdkInspect struct {
	Model string `json:"model,omitempty" jsonschema:"Optional singular model name"`
}

func (c *cliServer) sdkTools(s *mcp.Server, cfg builder.Config) {
	cfg.Save = false
	mcp.AddTool(s, "forest_sdk_inspect", "Read public model fields, relations and allowed methods from the saved plan. Narrow to one model when possible.", func(_ context.Context, in sdkInspect) (generate.Contract, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		d, err := builder.Load(c.root, cfg.File)
		if err != nil {
			return generate.Contract{}, err
		}
		if d == nil {
			return generate.Contract{}, errors.New("save a plan before inspecting clients")
		}
		return builder.InspectSDK(d, in.Model)
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
	for _, name := range []string{"forest_sdk_diff", "forest_sdk_validate"} {
		mcp.AddTool(s, name, "Check SDK drift, supported targets and breaking changes against the last build. See current and blocked before syncing.", func(_ context.Context, _ struct{}) (builder.SDKReport, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			d, err := builder.Load(c.root, cfg.File)
			if err != nil {
				return builder.SDKReport{}, err
			}
			if d == nil {
				return builder.SDKReport{}, errors.New("save a plan to check SDK drift")
			}
			out, err := builder.SDKStatus(cfg, d)
			if name == "forest_sdk_validate" {
				out.Changes = generate.ContractChanges{}
			}
			return out, err
		}, mcp.ReadOnly(), mcp.OpenWorld(false))
	}
}

// hasSDKTarget checks the very same preview whose digest the agent reviewed.
func hasSDKTarget(p builder.Preview) bool { return slices.Contains(p.Extras, "sdk") }
