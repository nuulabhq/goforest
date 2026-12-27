package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/cmd/forest/internal/builder"
	"github.com/nuulabhq/goforest/internal/plugincatalog"
	"github.com/nuulabhq/goforest/plugin/manifest"
	"github.com/nuulabhq/goforest/plugin/registry"
	"github.com/nuulabhq/goforest/plugin/scaffold"
	"github.com/nuulabhq/goforest/plugin/security"
	"github.com/spf13/cobra"
)

type pluginFlags struct {
	source, from, trust, sha, digest, forestDir, sandboxImage string
	json, dry, manual, show                                   bool
}

func newPluginCmd() *cobra.Command {
	f := &pluginFlags{}
	cmd := &cobra.Command{Use: "plugin", Aliases: []string{"plugins"}, Short: "Create, inspect and manage versioned Forest plugins"}
	cmd.PersistentFlags().BoolVar(&f.json, "json", false, "Print compact JSON")
	cmd.PersistentFlags().BoolVar(&f.dry, "dry-run", false, "Preview without writing or executing code")
	cmd.PersistentPreRunE = func(sub *cobra.Command, args []string) error {
		// An unset CI variable must not silently disable the selected policy.
		for _, name := range []string{"trust", "registry", "from", "forest-dir", "sha256", "digest", "sandbox-image"} {
			if flag := sub.Flags().Lookup(name); flag != nil && flag.Changed && strings.TrimSpace(flag.Value.String()) == "" {
				return fmt.Errorf("--%s requires a nonempty value", name)
			}
		}
		return nil
	}
	cmd.AddCommand(f.newCommand(), newPluginServeCmd(), f.scanCommand())
	for _, spec := range []struct {
		use, short string
		args       cobra.PositionalArgs
	}{
		{"search [query]", "Find built-in plugins or search a static registry", cobra.ArbitraryArgs},
		{"inspect [publisher/name[@version]]", "Inspect capabilities, permissions and source before installing", cobra.MaximumNArgs(1)},
		{"publish [dir]", "Publish an immutable release into a local static registry", cobra.MaximumNArgs(1)},
		{"export", "Export the bundled examples into a local static registry", cobra.NoArgs},
		{"sync [dir]", "Regenerate typed clients and append reviewed database changes", cobra.MaximumNArgs(1)},
		{"test [dir]", "Check the contract and run a trusted plugin's Go tests", cobra.MaximumNArgs(1)},
		{"doctor [dir]", "Check generated files, installed versions and registration without executing code", cobra.MaximumNArgs(1)},
		{"list", "List the locked plugins in this app", cobra.NoArgs},
		{"add [publisher/name[@version]]", "Install a reviewed plugin as application source", cobra.MaximumNArgs(1)},
		{"update [publisher/name[@version]]", "Upgrade one plugin while preserving migration history", cobra.MaximumNArgs(1)},
		{"remove <publisher/name>", "Remove a managed plugin without dropping data", cobra.ExactArgs(1)},
	} {
		sub := &cobra.Command{Use: spec.use, Short: spec.short, Args: spec.args, RunE: f.run}
		flags := sub.Flags()
		switch sub.Name() {
		case "inspect", "add", "update":
			flags.StringVar(&f.from, "from", "", "Local plugin source directory")
			flags.StringVar(&f.trust, "trust", "", "Reviewed JSON map of publisher/name@version to SHA-256")
			flags.StringVar(&f.source, "registry", "", "Local or HTTPS static registry, defaults to built-in examples")
		case "search":
			flags.StringVar(&f.source, "registry", "", "Local or HTTPS static registry, defaults to built-in examples")
			flags.StringVar(&f.trust, "trust", "", "Reviewed JSON map of publisher/name@version to SHA-256")
		case "publish", "export":
			flags.StringVar(&f.source, "registry", "", "Local directory for the static registry")
		}
		if sub.Name() == "test" || sub.Name() == "publish" {
			flags.StringVar(&f.forestDir, "forest-dir", "", "Trusted local Forest checkout for offline plugin tests")
			flags.StringVar(&f.sha, "sha256", "", "Confirm a reviewed source digest before testing or publishing")
			flags.StringVar(&f.sandboxImage, "sandbox-image", "", "Run tests in a restricted local Docker image pinned by sha256: image ID")
		}
		if sub.Name() == "publish" {
			flags.Bool("test", false, "Run trusted local Go tests and record a passing result for this exact release")
		}
		if sub.Name() == "inspect" {
			flags.BoolVar(&f.show, "source", false, "Include all distributed files for code review")
		}
		if sub.Name() == "add" {
			flags.BoolVar(&f.manual, "manual", false, "Leave registration to the host")
		}
		if sub.Name() == "add" || sub.Name() == "update" {
			flags.StringVar(&f.forestDir, "forest-dir", "", "Plan a go.mod replacement with a trusted checkout containing the plugin SDK")
			flags.StringVar(&f.sha, "sha256", "", "Pin the exact source reviewed with inspect")
		}
		if sub.Name() == "add" || sub.Name() == "update" || sub.Name() == "remove" {
			flags.StringVar(&f.digest, "digest", "", "Apply only this exact preview")
		}
		cmd.AddCommand(sub)
	}
	return cmd
}
func (f *pluginFlags) newCommand() *cobra.Command {
	var o scaffold.Options
	var dir, publisher string
	var wizard bool
	cmd := &cobra.Command{Use: "new [publisher/name]", Short: "Scaffold an independent plugin with a typed action and tests", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			o.ID = args[0]
			if !strings.Contains(o.ID, "/") {
				o.ID = publisher + "/" + o.ID
			}
		}
		if len(args) == 0 || wizard {
			w := starterWizard{bufio.NewScanner(cmd.InOrStdin()), cmd.ErrOrStderr()}
			var err error
			o.ID, err = w.ask("Publisher/name", o.ID, func(s string) error {
				if !manifest.ValidID(s) {
					return errors.New("enter a lowercase identifier like acme/trails")
				}
				return nil
			})
			if err != nil {
				return err
			}
			if len(o.Features) == 0 {
				fmt.Fprintln(w.out, "The SDK includes REST. GraphQL includes a database blueprint.")
				for _, feature := range manifest.Features()[1:] {
					on, err := w.confirm("Include "+feature+"?", slices.Contains([]string{"rest", "sdk", "ai", "mcp"}, feature))
					if err != nil {
						return err
					}
					if on {
						o.Features = append(o.Features, feature)
					}
				}
				o.Features = append(o.Features, "service")
			}
			if o.Database == "" && (slices.Contains(o.Features, "database") || slices.Contains(o.Features, "graphql")) {
				o.Database = "sqlite"
				if err = w.choose(optionQuestion{"database", "Database", []string{"sqlite", "postgres", "mysql"}, &o.Database}); err != nil {
					return err
				}
			}
		}
		if dir == "" {
			_, dir, _ = strings.Cut(o.ID, "/")
		}
		result, err := createPlugin(dir, o, f.dry)
		if err != nil {
			return err
		}
		return bpPrint(cmd, f.json, result)
	}}
	flags := cmd.Flags()
	flags.StringVar(&publisher, "publisher", "local", "Publisher when name is unqualified")
	flags.StringVar(&dir, "dir", "", "Output directory (default plugin name)")
	flags.StringVar(&o.Version, "version", "v0.1.0", "Exact plugin version")
	flags.StringVar(&o.Description, "description", "", "Brief description")
	flags.StringVar(&o.Database, "database", "", "Generate migrations for sqlite, postgres or mysql")
	flags.StringSliceVar(&o.Features, "features", nil, "Comma-separated selection of "+strings.Join(manifest.Features(), ", "))
	flags.StringVar(&o.ForestDir, "forest-dir", "", "Use a trusted Forest SDK checkout in the development go.mod")
	flags.BoolVarP(&wizard, "interactive", "i", false, "Select optional features interactively")
	return cmd
}

func createPlugin(dir string, o scaffold.Options, dry bool) (map[string]any, error) {
	if o.ForestDir != "" {
		if _, err := pluginSDKRoot(o.ForestDir); err != nil {
			return nil, err
		}
	}
	files, err := scaffold.Files(o)
	if err != nil {
		return nil, err
	}
	b, err := registry.Pack(files)
	if err != nil {
		return nil, err
	}
	if err = checkPlugin(b); err != nil {
		return nil, err
	}
	if !dry {
		if err = writeStarter(dir, files, true); err != nil {
			return nil, err
		}
	}
	return map[string]any{"id": b.Manifest.ID, "directory": dir, "features": b.Manifest.Features, "files": slices.Sorted(maps.Keys(files)), "dry_run": dry, "next": "Scan with forest plugin scan. For your own trusted source, run go mod tidy, forest plugin doctor and forest plugin test. For a local SDK use --forest-dir <trusted Forest checkout> again when testing."}, nil
}

func (f *pluginFlags) run(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	if cmd.Flags().Changed("sandbox-image") && !localPluginImage.MatchString(f.sandboxImage) {
		return errors.New("provide a local sha256: image ID for --sandbox-image")
	}
	pins, err := readPluginTrust(f.trust)
	if err != nil {
		return err
	}
	catalog := pluginCatalog{f.source, pins}
	ref, dir := "", "."
	if len(args) > 0 {
		ref = args[0]
		dir = ref
	}
	out := func(x any, err error) error {
		if err != nil {
			return err
		}
		return bpPrint(cmd, f.json, x)
	}
	switch op := cmd.Name(); op {
	case "search":
		return out(catalog.search(ctx, strings.Join(args, " ")))
	case "inspect":
		if ref == "" && f.from == "" && f.source == "" {
			f.from = "."
		}
		b, e, err := catalog.resolve(ctx, ref, f.from)
		if err != nil {
			return err
		}
		return out(pluginSummary(b, e, f.show), nil)
	case "list":
		return out(installedPluginList(dir))
	case "doctor":
		return out(pluginCheckProject(dir))
	case "export", "publish":
		if f.source == "" {
			return errors.New("choose --registry <local-directory>")
		}
		var bundles []registry.Bundle
		if op == "export" {
			bundles, err = plugincatalog.Bundles()
		} else {
			var b registry.Bundle
			b, err = registry.ReadDir(dir)
			bundles = []registry.Bundle{b}
		}
		if err != nil {
			return err
		}
		runTests, _ := cmd.Flags().GetBool("test")
		if f.sandboxImage != "" && !runTests {
			return errors.New("publish --sandbox-image requires --test")
		}
		var entries []registry.Entry
		scans := map[string]security.Report{}
		for _, b := range bundles {
			scan, err := f.authorCheck(b)
			if err != nil {
				return err
			}
			scans[b.Manifest.ID] = scan
			if !f.dry {
				if runTests {
					if err := testPluginWithImage(ctx, b, f.forestDir, f.sandboxImage); err != nil {
						return err
					}
				}
				if _, err := registry.Publish(f.source, b); err != nil {
					return err
				}
				if runTests {
					if err := registry.RecordTests(f.source, b.SHA256); err != nil {
						return fmt.Errorf("published release, could not record test result: %w", err)
					}
				}
			}
			tier := "community"
			if op == "export" {
				tier = "official"
			}
			entries = append(entries, b.Entry(tier))
		}
		return out(map[string]any{"entries": entries, "security": scans, "dry_run": f.dry, "registry": f.source}, nil)
	case "sync", "test":
		b, err := registry.ReadDir(dir)
		if err != nil {
			return err
		}
		if op == "sync" {
			edits, err := pluginSyncEdits(b)
			if err != nil {
				return err
			}
			sql := map[string]string{}
			for _, e := range edits {
				if strings.HasSuffix(e.Path, ".sql") {
					sql[e.Path] = string(e.After)
				}
			}
			if !f.dry {
				root, err := os.OpenRoot(dir)
				if err != nil {
					return err
				}
				defer root.Close()
				// Pin the source manifest too when regenerating derived files.
				raw := []byte(b.Files[manifest.Filename])
				edits = append(edits, builder.Edit{Path: manifest.Filename, Before: raw, After: raw})
				if err = builder.ApplyEdits(root, edits); err != nil {
					return err
				}
			}
			return out(map[string]any{"dry_run": f.dry, "changes": pluginChanges(edits), "migration_sql": sql}, nil)
		}
		scan, err := f.authorCheck(b)
		if err != nil {
			return err
		}
		if !f.dry {
			if err := testPluginWithImage(ctx, b, f.forestDir, f.sandboxImage); err != nil {
				return err
			}
		}
		return out(map[string]any{"plugin": b.Manifest.ID, "security": scan, "tested": !f.dry}, nil)
	default:
		return out(f.install(ctx, ".", op, ref, catalog))
	}
}

func (f pluginFlags) install(ctx context.Context, dir, op, ref string, catalog pluginCatalog) (pluginPlan, error) {
	var b registry.Bundle
	var entry registry.Entry
	var err error
	id := ref
	if op != "remove" {
		b, entry, err = catalog.resolve(ctx, ref, f.from)
		if err != nil {
			return pluginPlan{}, err
		}
		id = b.Manifest.ID
		if f.sha != "" && f.sha != entry.SHA256 {
			return pluginPlan{}, errors.New("plugin differs from --sha256")
		}

	}
	app, err := openPluginApp(filepath.Clean(dir))
	if err != nil {
		return pluginPlan{}, err
	}
	defer app.root.Close()
	p, err := app.plan(op, id, b, entry, f.manual, f.forestDir)
	if err != nil {
		return p, err
	}
	if f.digest != "" && f.digest != p.Digest {
		return p, errors.New("plugin plan changed, review --dry-run again")
	}
	if !f.dry {
		if p.Entry.Tier == "community" {
			if f.trust != "" || p.Security.Status == security.Review {
				return p, errors.New("external release requires an exact operator pin in --trust after source review")
			}
			if f.sha == "" && f.digest == "" {
				return p, errors.New("review with --dry-run, then pin --sha256 or --digest")
			}
		}
		if err = applyPluginPlan(app, p); err != nil {
			return p, err
		}
		p.Applied = true
	}
	return p, nil
}

func (f pluginFlags) authorCheck(b registry.Bundle) (security.Report, error) {
	scan := b.Scan()
	if err := checkPluginWithScan(b, scan); err != nil {
		return scan, err
	}
	if f.sha != "" && f.sha != b.SHA256 {
		return scan, errors.New("plugin differs from --sha256")
	}
	if !f.dry && scan.Status == security.Review && f.sha == "" {
		return scan, errors.New("review findings with forest plugin scan, then confirm --sha256 before testing or publishing")
	}
	return scan, nil
}
