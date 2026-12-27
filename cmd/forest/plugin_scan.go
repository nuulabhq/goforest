package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/nuulabhq/goforest/plugin/manifest"
	"github.com/nuulabhq/goforest/plugin/registry"
	"github.com/nuulabhq/goforest/plugin/security"
	"github.com/spf13/cobra"
)

type scanOptions struct{ strict, advisories bool }

func (o *scanOptions) flags(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&o.strict, "strict", false, "Fail on review findings as well as blocks")
	cmd.Flags().BoolVar(&o.advisories, "advisories", false, "Send exact dependency names and versions to OSV to check for advisories")
}

func (o scanOptions) check(ctx context.Context, r *security.Report) error {
	if o.advisories && r.Status != security.Block {
		if err := r.CheckAdvisories(ctx); err != nil {
			return err
		}
	}
	return r.Enforce(o.strict)
}

// A failing scan still produces the structured report on stdout for CI.
func printScan(cmd *cobra.Command, compact bool, result any, err error) error {
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	if printErr := bpPrint(cmd, compact, result); printErr != nil {
		return printErr
	}
	return err
}

func newPackageCmd() *cobra.Command {
	parent := &cobra.Command{Use: "package", Aliases: []string{"packages"}, Short: "Inspect third-party package source"}
	var compact bool
	var sha string
	var options scanOptions
	scan := &cobra.Command{Use: "scan [dir]", Short: "Inspect local Go and JavaScript package source without running it", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		dir := "."
		if len(args) > 0 {
			dir = args[0]
		}
		report, err := security.ScanDir(dir)
		if err != nil {
			return err
		}
		if cmd.Flags().Changed("sha256") && report.SourceSHA256 != sha {
			rejectPin(&report, "Package source differs from the reviewed --sha256 digest.")
		}
		err = options.check(cmd.Context(), &report)
		return printScan(cmd, compact, report, err)
	}}
	options.flags(scan)
	scan.Flags().StringVar(&sha, "sha256", "", "Require the exact reviewed source_sha256 from a prior package scan")
	parent.PersistentFlags().BoolVar(&compact, "json", false, "Print compact JSON")
	parent.AddCommand(scan)
	return parent
}

type pluginScan struct {
	Scope   string `json:"scope"`
	ID      string `json:"id"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	security.Report
}

func scanBundle(b registry.Bundle) pluginScan {
	return pluginScan{"release", b.Manifest.ID, b.Manifest.Version, b.SHA256, b.Scan()}
}

func (f *pluginFlags) scanCommand() *cobra.Command {
	var options scanOptions
	var installed bool
	cmd := &cobra.Command{Use: "scan [publisher/name[@version]]", Short: "Scan a release, local plugin, or all installed plugins without running code", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		pins, err := readPluginTrust(f.trust)
		if err != nil {
			return err
		}
		catalog := pluginCatalog{f.source, pins}
		if installed {
			if len(args) > 0 || f.from != "" {
				return errors.New("--installed scans the current application only")
			}
			if f.source != "" && pins == nil {
				return errors.New("supply --trust to verify installed releases against --registry")
			}
			result, err := catalog.installedScans(ctx, ".", options)
			if result == nil {
				return err
			}
			return printScan(cmd, f.json, result, err)
		}
		ref := ""
		if len(args) > 0 {
			ref = args[0]
		} else if f.from == "" && f.source == "" {
			f.from = "."
		}
		b, entry, err := catalog.resolve(ctx, ref, f.from)
		if err != nil {
			return err
		}
		scan := scanBundle(b)
		if pins != nil && entry.Tier == "community" {
			rejectPin(&scan.Report, "External plugin does not match a reviewed --trust pin.")
		}
		err = options.check(ctx, &scan.Report)
		return printScan(cmd, f.json, scan, err)
	}}
	options.flags(cmd)
	cmd.Flags().BoolVar(&installed, "installed", false, "Scan all managed plugins in this application")
	cmd.Flags().StringVar(&f.from, "from", "", "Local plugin source directory")
	cmd.Flags().StringVar(&f.source, "registry", "", "Local or HTTPS static registry")
	cmd.Flags().StringVar(&f.trust, "trust", "", "Enforce reviewed external release pins")
	return cmd
}

func (c pluginCatalog) installedScans(ctx context.Context, dir string, options scanOptions) (map[string]any, error) {
	app, err := openPluginApp(dir)
	if err != nil {
		return nil, err
	}
	defer app.root.Close()
	reports := map[string]security.Report{}
	var failures []error
	for _, id := range slices.Sorted(maps.Keys(app.sources)) {
		b := app.sources[id]
		r := b.Scan()
		if err := r.Enforce(options.strict); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", id, err))
		}
		if c.trust != nil {
			if err := c.verifyInstalled(ctx, b, app.lock.Plugins[id]); err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", id, err))
			}
		}
		reports[id] = r
	}
	out := map[string]any{"plugins": reports}
	if options.advisories && len(failures) == 0 {
		// The application's module replaces the plugin's go.mod at installation.
		r := security.Scan(map[string]string{"go.mod": string(app.gomod)})
		if err := options.check(ctx, &r); err != nil {
			failures = append(failures, err)
		}
		out["host"] = r
	}
	out["ok"] = len(failures) == 0
	if len(failures) > 0 {
		messages := make([]string, len(failures))
		for i, err := range failures {
			messages[i] = err.Error()
		}
		out["errors"] = messages
	}
	return out, errors.Join(failures...)
}

// A modified lock file cannot authorize modified source. Recreate the installed
// bytes from the independently pinned bundle, excluding module metadata.
func (c pluginCatalog) verifyInstalled(ctx context.Context, installed registry.Bundle, lock installedPlugin) error {
	ref := installed.Manifest.ID + "@" + installed.Manifest.Version
	b, _, err := (pluginCatalog{}).resolve(ctx, ref, "")
	if err != nil || b.SHA256 != lock.SHA256 {
		if c.source == "" || c.trust[ref] != lock.SHA256 {
			return errors.New("missing reviewed registry and matching trust pin")
		}
		b, err = registry.Fetch(ctx, c.source, ref)
		if err != nil {
			return err
		}
		if b.SHA256 != c.trust[ref] {
			return errors.New("external release differs from reviewed pin")
		}
	}
	if err := b.Scan().Enforce(false); err != nil {
		return err
	}
	files := maps.Clone(b.Files)
	delete(files, "go.mod")
	delete(files, "go.sum")
	if !maps.Equal(files, installed.Files) {
		return errors.New("installed source differs from reviewed release")
	}
	return nil
}

func pluginCapabilityChanges(old, next manifest.Manifest) []string {
	var changes []string
	for _, name := range next.Config {
		if !slices.Contains(old.Config, name) {
			changes = append(changes, "new config "+name)
		}
	}
	for _, name := range next.Features {
		if !old.Has(name) {
			changes = append(changes, "new feature "+name)
		}
	}
	previous := map[string]manifest.Action{}
	for _, a := range old.Actions {
		previous[a.Name] = a
	}
	for _, a := range next.Actions {
		before, found := previous[a.Name]
		change := func(s string) { changes = append(changes, a.Name+" "+s) }
		if !found {
			change("new action")
		}
		if a.REST != "" && a.REST != before.REST {
			change("exposes REST " + a.REST)
		}
		if a.SDK && !before.SDK {
			change("exposes SDK")
		}
		if a.AI && !before.AI {
			change("exposes AI")
		}
		if a.MCP && !before.MCP {
			change("exposes MCP")
		}
		if before.Approval && !a.Approval {
			change("removes approval")
		}
		if before.ReadOnly && !a.ReadOnly {
			change("allows writes")
		}
		if a.Permission != before.Permission {
			change(fmt.Sprintf("permission %q to %q", before.Permission, a.Permission))
		}
	}
	return changes
}

func rejectPin(r *security.Report, message string) {
	r.Status = security.Block
	r.Findings = append(r.Findings, security.Finding{Severity: security.Block, Code: "trust.mismatch", Message: message})
}
