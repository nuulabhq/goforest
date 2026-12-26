package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	bp "github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/cmd/forest/internal/builder"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/anthropic"
	"github.com/nuulabhq/goforest/llm/gemini"
	"github.com/nuulabhq/goforest/llm/openai"
	"github.com/spf13/cobra"
)

type blueprintFlags struct {
	file, format, module, forestDir, dialect, database, from, provider, model, prompt string
	readAll                                                                           string
	interactive                                                                       bool
	dry, save, verify, repair, all, rest, graphql, orm, json                          bool
	read, write, extras, targets                                                      []string
}

func (f *blueprintFlags) bind(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.StringVar(&f.file, "plan", builder.DefaultFile, "Project-relative blueprint (.yaml or .json)")
	flags.BoolVar(&f.json, "json", false, "Print compact JSON")
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
}
func (f *blueprintFlags) bindTask(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.StringVar(&f.provider, "ai", "", "Send the task and schema names/types to openai, anthropic or gemini")
	flags.StringVar(&f.model, "model", "", "Provider model override")
	flags.BoolVar(&f.orm, "orm-context", false, "Include local ORM declaration names and types in planning")
}
func (f *blueprintFlags) bindAPI(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.BoolVar(&f.rest, "rest", false, "Enable REST")
	flags.BoolVar(&f.graphql, "graphql", false, "Enable GraphQL")
	flags.StringVar(&f.readAll, "read-all", "", "Grant one authenticated role read access to every eligible model. Review sensitive fields first")
	flags.StringArrayVar(&f.read, "read", nil, "Grant Model:role:field,field (repeatable)")
	flags.StringArrayVar(&f.write, "write", nil, "Grant Model:role:field,field for writes after granting reads")
}
func (f *blueprintFlags) bindBuild(cmd *cobra.Command) {
	f.bind(cmd)
	f.bindAPI(cmd)
	flags := cmd.Flags()
	flags.StringVar(&f.module, "module", "", "Module path for a new application")
	flags.StringVar(&f.forestDir, "forest-dir", "", "Trusted Forest source checkout for local development")
	flags.BoolVar(&f.dry, "dry-run", false, "Preview files and SQL without writing or running tests")
	flags.BoolVar(&f.verify, "verify", false, "Resolve dependencies, compile and run tests in this trusted project")
	flags.BoolVar(&f.repair, "repair", false, "Restore missing generated files from a clean plan and verify")
	flags.BoolVar(&f.all, "all", false, "Include SDK, admin, policies, events, tests, factories and seed")
	flags.StringSliceVar(&f.extras, "include", nil, "Additional generated artifacts ("+strings.Join(builder.All, ", ")+")")
}

func bpPrint(cmd *cobra.Command, compact bool, v any) error {
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetEscapeHTML(false)
	if !compact {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}
func bpSummary(d *bp.Document) map[string]any {
	models := map[string]any{}
	for name, m := range d.Models {
		models[name] = map[string]any{"table": m.Table, "fields": slices.Sorted(maps.Keys(m.Fields)), "relations": slices.Sorted(maps.Keys(m.Relations)), "tenant": m.Tenant, "read": api.CanRead(m), "write": api.CanWrite(m)}
	}
	return map[string]any{"name": d.Name, "database": d.Database, "rest": d.REST, "graphql": d.GraphQL, "models": models, "questions": d.Questions, "warnings": bp.Lint(d)}
}

func modelClient(provider, model string) (core.LLM, error) {
	if provider == "" && model == "" {
		return nil, nil
	}
	var client core.LLM
	var key string
	switch provider {
	case "openai":
		key = os.Getenv("OPENAI_API_KEY")
		var opts []openai.Option
		if model != "" {
			opts = append(opts, openai.WithModel(model))
		}
		client = openai.New(key, opts...)
	case "anthropic":
		key = os.Getenv("ANTHROPIC_API_KEY")
		var opts []anthropic.Option
		if model != "" {
			opts = append(opts, anthropic.WithModel(model))
		}
		client = anthropic.New(key, opts...)
	case "gemini":
		key = os.Getenv("GEMINI_API_KEY")
		var opts []gemini.Option
		if model != "" {
			opts = append(opts, gemini.WithModel(model))
		}
		client = gemini.New(key, opts...)
	default:
		return nil, errors.New("choose --ai openai, anthropic or gemini")
	}
	if key == "" {
		return nil, fmt.Errorf("set %s_API_KEY in the environment", strings.ToUpper(provider))
	}
	return client, nil
}

func (f *blueprintFlags) propose(ctx context.Context, task string, d *bp.Document) (*bp.Document, error) {
	client, err := modelClient(f.provider, f.model)
	if err != nil {
		return nil, err
	}
	r := builder.Request{Task: task, Base: d, Database: f.dialect, Model: client}
	if f.orm {
		r.Context, err = builder.ORMContext(".")
		if err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	d, err = builder.Plan(ctx, r)
	if err == nil && r.Base == nil && (f.graphql || f.rest) {
		d.REST, d.GraphQL = f.rest, f.graphql
	}
	return d, err
}

func applyGrants(d *bp.Document, reads, writes []string) error {
	for pass, grants := range [][]string{reads, writes} {
		for _, g := range grants {
			parts := strings.Split(g, ":")
			if len(parts) != 3 {
				return errors.New("expected Model:role:field,field")
			}
			name, role, fields := parts[0], parts[1], strings.Split(parts[2], ",")
			m, ok := d.Models[name]
			if !ok {
				return fmt.Errorf("unknown model %s", name)
			}
			roles, cols := &m.Policy.Read, &m.Policy.Fields
			if pass == 1 {
				roles, cols = &m.Policy.Write, &m.Policy.Writable
			}
			if len(*roles) > 0 && !slices.Equal(*cols, fields) {
				return fmt.Errorf("%s shares a field list across roles, review policy in the plan", name)
			}
			if !slices.Contains(*roles, role) {
				*roles = append(*roles, role)
			}
			*cols = fields
			d.Models[name] = m
		}
	}
	return bp.Validate(d)
}

func (f *blueprintFlags) options(d *bp.Document) error {
	if f.rest || f.graphql {
		d.REST = d.REST || f.rest
		d.GraphQL = d.GraphQL || f.graphql
	}
	if f.readAll != "" {
		if f.readAll == "public" || len(f.read) > 0 {
			return errors.New("--read-all requires one authenticated role and cannot be combined with --read")
		}
		for name, m := range d.Models {
			if len(m.PrimaryKey) == 0 {
				continue
			}
			if len(m.Policy.Read) > 0 {
				return fmt.Errorf("%s already has a policy, edit it in the plan", name)
			}
			cols := []string{}
			for _, key := range slices.Sorted(maps.Keys(m.Fields)) {
				if key == m.Tenant || m.Fields[key].Sensitive || bp.IsSensitive(key) {
					continue
				}
				cols = append(cols, key)
			}
			if len(cols) == 0 {
				continue
			}
			m.Policy.Read = []string{f.readAll}
			m.Policy.Fields = cols
			d.Models[name] = m
		}
	}
	return applyGrants(d, f.read, f.write)
}
func (f *blueprintFlags) config() builder.Config {
	c := builder.Config{Root: ".", File: f.file, Module: f.module, ForestDir: f.forestDir, Extras: f.extras}
	if f.all {
		c.Extras = builder.All
	}
	return c
}
func loadBP(file string) (*bp.Document, error) {
	d, err := builder.Load(".", file)
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, fmt.Errorf("no %s, start with forest plan or forest schema pull", file)
	}
	return d, nil
}

func newBlueprintPlanCmd() *cobra.Command {
	f := &blueprintFlags{}
	cmd := &cobra.Command{Use: "plan [description]", Short: "Draft a relational application or review a saved blueprint", Args: cobra.ArbitraryArgs, RunE: func(cmd *cobra.Command, args []string) error {
		base, revision, err := builder.LoadRevision(".", f.file)
		if err != nil {
			return err
		}
		task := strings.Join(args, " ")
		interactive := f.interactive || len(args) == 0
		wizard := starterWizard{in: bufio.NewScanner(cmd.InOrStdin()), out: cmd.ErrOrStderr()}
		if interactive {
			task, err = f.askPlan(wizard, task, base)
			if err != nil {
				return err
			}
		}
		d, err := f.propose(cmd.Context(), task, base)
		if err != nil {
			return err
		}
		if err = f.options(d); err != nil {
			return err
		}
		result := bpSummary(d)
		if interactive && !f.dry {
			fmt.Fprintf(wizard.out, "Proposed models: %s\n", strings.Join(slices.Sorted(maps.Keys(d.Models)), ", "))
			for _, q := range d.Questions {
				fmt.Fprintln(wizard.out, q)
			}
			ok, err := wizard.confirm("Save the proposed plan to "+f.file+"?", false)
			if err != nil {
				return err
			}
			f.save = ok
			f.dry = !ok
		}
		if !f.dry && (base == nil || f.save) {
			if err := builder.SaveRevision(".", f.file, d, base, revision); err != nil {
				return err
			}
			result["saved"] = f.file
		} else {
			result = reviewPlan(f.file, revision, d)
		}
		return bpPrint(cmd, f.json, result)
	}}
	f.bind(cmd)
	f.bindTask(cmd)
	f.bindAPI(cmd)
	cmd.Flags().BoolVarP(&f.interactive, "interactive", "i", false, "Ask about the database, tenant scope and API before saving")
	cmd.Flags().BoolVar(&f.dry, "dry-run", false, "Preview without saving")
	cmd.Flags().BoolVar(&f.save, "save", false, "Update an existing blueprint after review")
	cmd.Flags().StringVar(&f.dialect, "dialect", "", "sqlite (default), postgres or mysql")
	cmd.AddCommand(newPlanApplyCmd())
	for _, action := range []string{"show", "validate", "diff"} {
		opt := &blueprintFlags{}
		sub := &cobra.Command{Use: action, Short: map[string]string{"show": "Summarize the saved plan and grants", "validate": "Validate the plan, relational constraints and API", "diff": "Preview generated files and migrations"}[action], Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
			d, err := loadBP(opt.file)
			if err != nil {
				return err
			}
			if action == "show" {
				summary := bpSummary(d)
				summary["saved"] = opt.file
				return bpPrint(cmd, opt.json, summary)
			}
			p, err := builder.Prepare(opt.config(), d)
			if err != nil {
				return err
			}
			if action == "validate" {
				p.SQL = ""
			}
			if err := bpPrint(cmd, opt.json, p); err != nil {
				return err
			}
			if len(p.Blocked) > 0 {
				return errors.New("plan has unresolved blockers")
			}
			return nil
		}}
		opt.bind(sub)
		sub.Flags().StringVar(&opt.forestDir, "forest-dir", "", "Trusted Forest source checkout")
		cmd.AddCommand(sub)
	}
	return cmd
}

func newBlueprintExportCmd() *cobra.Command {
	parent := &cobra.Command{Use: "blueprint", Short: "Export the normalized application blueprint"}
	f := &blueprintFlags{}
	export := &cobra.Command{Use: "export", Short: "Print a portable YAML, JSON or Mermaid representation", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		d, err := loadBP(f.file)
		if err != nil {
			return err
		}
		if f.json {
			f.format = "json"
		}
		data, err := builder.Encode(d, f.format)
		if err != nil {
			return err
		}
		_, err = cmd.OutOrStdout().Write(data)
		return err
	}}
	f.bind(export)
	export.Flags().StringVar(&f.format, "format", "yaml", "yaml, json or mermaid")
	parent.AddCommand(export)
	return parent
}

func newBlueprintBuildCmd(kind string) *cobra.Command {
	f := &blueprintFlags{}
	cmd := &cobra.Command{Use: kind, Args: cobra.NoArgs, Short: "Generate " + kind + " from a reviewed blueprint", RunE: func(cmd *cobra.Command, _ []string) error {
		if kind == "sdk" {
			if f.all {
				f.targets = []string{"all"}
				f.all = false
			}
			options, err := builder.SDKExtras(f.targets)
			if err != nil {
				return err
			}
			f.extras = append(f.extras, options...)
		} else if kind != "api" && kind != "build" {
			f.extras = append(f.extras, kind)
		}
		return f.build(cmd, kind)
	}}
	f.bindBuild(cmd)
	if kind == "sdk" {
		cmd.Flags().StringSliceVar(&f.targets, "target", nil, "typescript, swift, kotlin, dart or all (repeatable)")
		cmd.Flags().Lookup("all").Usage = "Generate all SDK targets"
	}
	if kind == "build" {
		cmd.Short = "Generate a complete Forest app and reviewable migrations"
		f.bindTask(cmd)
		cmd.Flags().StringVar(&f.prompt, "prompt", "", "Draft and build a plan in one pass")
		cmd.Flags().StringVar(&f.dialect, "dialect", "", "Database engine for --prompt")
		for _, action := range []string{"status", "verify", "repair"} {
			opt := &blueprintFlags{}
			child := &cobra.Command{Use: action, Short: map[string]string{"status": "Report drift from the reviewed plan", "verify": "Compile and run the trusted project's tests", "repair": "Restore missing generated files and run tests"}[action], Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
				opt.dry = action == "status"
				opt.repair = action == "repair"
				return opt.build(cmd, action)
			}}
			opt.bind(child)
			cmd.AddCommand(child)
		}
	} else if kind == "api" {
		f.bindDB(cmd)
		cmd.Flags().StringVar(&f.from, "from", "plan", "plan or database (metadata only)")
	}
	return cmd
}

func (f *blueprintFlags) build(cmd *cobra.Command, kind string) error {
	c := f.config()
	if f.repair && f.dry {
		return errors.New("repair requires write access, use build status for a preview")
	}
	if kind == "verify" || kind == "repair" {
		if _, err := loadBP(f.file); err != nil {
			return err
		}
		if f.repair {
			p, err := builder.Repair(c)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "Restored %d files\n", len(p.Create))
		}
		result, err := verifyBlueprint(cmd.Context(), ".", f.repair)
		if e := bpPrint(cmd, f.json, result); e != nil {
			return e
		}
		return err
	}
	d, rev, err := builder.LoadRevision(".", f.file)
	c.Revision = rev
	if err != nil {
		return err
	}
	if f.from == "database" {
		if d != nil {
			return errors.New("plan already exists, use --from plan to retain reviewed policies")
		}
		d, w, err := f.inspect(cmd.Context())
		if err != nil {
			return err
		}
		for _, note := range w {
			fmt.Fprintln(cmd.ErrOrStderr(), note)
		}
		c.Baseline = d
		c.Save = true
		copy, err := bp.Decode(mustBlueprintJSON(d))
		if err != nil {
			return err
		}
		return f.generate(cmd, kind, c, copy)
	}
	if f.from != "" && f.from != "plan" {
		return errors.New("choose --from plan or database")
	}
	if f.prompt != "" {
		if d != nil {
			return errors.New("use forest plan --save to review changes to an existing plan")
		}
		d, err = f.propose(cmd.Context(), f.prompt, d)
		if err != nil {
			return err
		}
		c.Save = true
	} else if f.provider != "" || f.model != "" || f.orm {
		return errors.New("AI settings and ORM context require --prompt")
	}
	if d == nil {
		return fmt.Errorf("no %s, start with forest plan or forest schema pull", f.file)
	}
	return f.generate(cmd, kind, c, d)
}
func mustBlueprintJSON(d *bp.Document) []byte { b, _ := json.Marshal(d); return b }

func (f *blueprintFlags) generate(cmd *cobra.Command, kind string, c builder.Config, d *bp.Document) error {
	if kind == "api" && !f.rest && !f.graphql && !d.REST && !d.GraphQL {
		f.rest = true
	}
	if err := f.options(d); err != nil {
		return err
	}
	c.Save = c.Save || f.rest || f.graphql || f.readAll != "" || len(f.read)+len(f.write) > 0
	p, err := builder.Prepare(c, d)
	if err != nil {
		return err
	}
	if !f.dry {
		p.SQL = ""
	}
	if err = bpPrint(cmd, f.json, p); err != nil {
		return err
	}
	if len(p.Blocked) != 0 {
		return errors.New("resolve blockers before building")
	}
	if f.dry {
		return nil
	}
	if p.Readable == 0 && (d.GraphQL || d.REST) {
		fmt.Fprintln(cmd.ErrOrStderr(), "No models exposed. Grant reads with --read or review the policy in your plan.")
	}
	if err = p.Apply(); err != nil {
		return err
	}
	if f.verify || f.repair {
		report, err := verifyBlueprint(cmd.Context(), ".", false)
		if err != nil && f.repair {
			c.Revision = ""
			c.Save = false
			if _, restoreErr := builder.Repair(c); restoreErr != nil {
				return errors.Join(err, restoreErr)
			}
			report, err = verifyBlueprint(cmd.Context(), ".", true)
		}
		if err != nil {
			_ = bpPrint(cmd, false, report)
			return err
		}
		if report.Passed == 0 {
			fmt.Fprintln(cmd.ErrOrStderr(), "Project compiled. No tests passed. Add --include tests to generate checks.")
		} else {
			fmt.Fprintf(cmd.ErrOrStderr(), "Verified project (%d tests passed)\n", report.Passed)
		}
	}
	return nil
}

func (f *blueprintFlags) askPlan(w starterWizard, task string, base *bp.Document) (string, error) {
	var err error
	if task == "" {
		task, err = w.ask("What should the app track?", "", func(s string) error {
			if s == "" {
				return errors.New("describe your models, for example customers and orders")
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	if base != nil {
		return task, nil
	}
	choices := func(allowed ...string) func(string) error {
		return func(s string) error {
			if !slices.Contains(allowed, s) {
				return fmt.Errorf("choose %s", strings.Join(allowed, ", "))
			}
			return nil
		}
	}
	if f.dialect == "" {
		f.dialect, err = w.ask("Which database? (sqlite, postgres, mysql)", "sqlite", choices("sqlite", "postgres", "mysql"))
		if err != nil {
			return "", err
		}
	}
	if !strings.Contains(strings.ToLower(task), "tenant") {
		multi, err := w.confirm("Scope each record to a tenant?", false)
		if err != nil {
			return "", err
		}
		if multi {
			task = "Multi-tenant. " + task
		}
	}
	if !f.rest && !f.graphql {
		transport, err := w.ask("Which API? (rest, graphql, both)", "rest", choices("rest", "graphql", "both"))
		if err != nil {
			return "", err
		}
		f.rest = transport != "graphql"
		f.graphql = transport != "rest"
	}
	return task, nil
}
