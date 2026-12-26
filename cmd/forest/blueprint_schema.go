package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	bp "github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/dbconn"
	"github.com/nuulabhq/goforest/blueprint/dbschema"
	"github.com/nuulabhq/goforest/cmd/forest/internal/builder"
	"github.com/spf13/cobra"
)

func (f *blueprintFlags) bindDB(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.dialect, "dialect", "", "Engine for DATABASE_URL (sqlite, postgres or mysql)")
	cmd.Flags().StringVar(&f.database, "database", "", "Connection name, e.g. production uses FOREST_PRODUCTION_URL and FOREST_PRODUCTION_DIALECT")
}

var profileName = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9_]{0,48}$")

func (f *blueprintFlags) inspect(ctx context.Context) (*bp.Document, []string, error) {
	key, engine := "DATABASE_URL", f.dialect
	switch f.database {
	case "sqlite", "postgres", "mysql":
		if engine != "" && engine != f.database {
			return nil, nil, errors.New("conflicting database and dialect")
		}
		engine = f.database
	case "":
	default:
		if !profileName.MatchString(f.database) {
			return nil, nil, errors.New("use a profile name, keep credentials in the environment")
		}
		prefix := "FOREST_" + strings.ToUpper(f.database)
		key = prefix + "_URL"
		if engine == "" {
			engine = os.Getenv(prefix + "_DIALECT")
		}
	}
	if os.Getenv(key) == "" {
		return nil, nil, fmt.Errorf("set %s in the environment", key)
	}
	if engine == "" {
		return nil, nil, errors.New("specify --dialect sqlite, postgres or mysql")
	}
	return inspectBlueprint(ctx, engine, os.Getenv(key))
}
func inspectBlueprint(ctx context.Context, engine, dsn string) (*bp.Document, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	db, err := dbconn.Inspect(engine, dsn)
	if err != nil {
		return nil, nil, err
	}
	defer db.Close()
	doc, warnings, err := dbschema.Inspect(ctx, db, engine)
	// Database errors can include connection strings and credentials.
	if err != nil {
		return nil, nil, errors.New("could not inspect catalog, check connection, metadata permissions and supported table names")
	}
	if len(doc.Models) == 0 {
		return doc, warnings, nil
	}
	for name, m := range doc.Models {
		if field, ok := m.Fields["tenant_id"]; ok && !field.Nullable {
			switch field.Type {
			case "int", "bigint", "string", "text", "uuid":
				m.Tenant = "tenant_id"
				doc.Models[name] = m
			}
		}
	}
	if err = bp.Normalize(doc); err != nil {
		return nil, nil, err
	}
	if err = bp.Validate(doc); err != nil {
		return nil, nil, err
	}
	return doc, warnings, nil
}

func newBlueprintSchemaCmd() *cobra.Command {
	parent := &cobra.Command{Use: "schema", Short: "Inspect relational metadata and compare it to a blueprint"}
	for _, action := range []string{"inspect", "pull", "diff", "visualize", "lint"} {
		f := &blueprintFlags{}
		cmd := &cobra.Command{Use: action, Short: map[string]string{"inspect": "Read catalog metadata without sampling rows", "pull": "Save a private plan and imported baseline", "diff": "Show changes from a live catalog to the saved plan", "visualize": "Print a Mermaid ER diagram", "lint": "Check keys, indexes and access scopes"}[action], Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			var live, d *bp.Document
			var err error
			if action == "diff" {
				d, err = loadBP(f.file)
				if err != nil {
					return err
				}
				if f.database == "" && f.dialect == "" {
					f.dialect = d.Database
				}
			}
			if action == "inspect" || action == "pull" || action == "diff" || f.database != "" || f.dialect != "" {
				var warnings []string
				live, warnings, err = f.inspect(cmd.Context())
				if err != nil {
					return err
				}
				for _, w := range warnings {
					fmt.Fprintln(cmd.ErrOrStderr(), w)
				}
			}
			switch action {
			case "inspect":
				return bpPrint(cmd, f.json, live)
			case "pull":
				if !f.dry {
					if err := builder.Save(".", f.file, live, nil, live); err != nil {
						return err
					}
				}
				return bpPrint(cmd, f.json, bpSummary(live))
			case "diff":
				delta, err := dbschema.Diff(live, d)
				if err != nil {
					return err
				}
				if f.json || len(delta.Blocked) > 0 {
					err = bpPrint(cmd, f.json, delta)
				} else if len(delta.Up) == 0 {
					_, err = fmt.Fprintln(cmd.OutOrStdout(), "No schema changes.")
				} else {
					_, err = fmt.Fprint(cmd.OutOrStdout(), delta.SQL())
				}
				if err == nil && len(delta.Blocked) > 0 {
					return errors.New("changes require manual review")
				}
				return err
			default:
				d = live
				if d == nil {
					d, err = loadBP(f.file)
					if err != nil {
						return err
					}
				}
				if action == "lint" {
					return bpPrint(cmd, f.json, map[string]any{"warnings": bp.Lint(d), "questions": d.Questions})
				}
				_, err = fmt.Fprint(cmd.OutOrStdout(), bp.Mermaid(d))
				return err
			}
		}}
		f.bind(cmd)
		f.bindDB(cmd)
		if action == "pull" {
			cmd.Flags().BoolVar(&f.dry, "dry-run", false, "Preview imported plan without writing")
		}
		parent.AddCommand(cmd)
	}
	return parent
}

// Execution is a separate capability. No database or provider credentials
// are supplied to the generated tests, including during a repair.
func verifyBlueprint(ctx context.Context, root string, repair bool) (testReport, error) {
	return testBlueprint(ctx, root, repair, true)
}

func testBlueprint(ctx context.Context, root string, repair, allowWrite bool) (testReport, error) {
	if info, err := os.Lstat(filepath.Join(root, "go.mod")); err != nil || !info.Mode().IsRegular() {
		return testReport{}, errors.New("verification requires a regular go.mod at the application root")
	}
	mode := "-mod=readonly"
	if allowWrite {
		mode = "-mod=mod"
	} else if repair {
		return testReport{}, errors.New("repair requires write permission")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if repair {
		if _, err := runLocal(ctx, root, "", "go", "mod", "tidy"); err != nil {
			return testReport{}, err
		}
	}
	report, err := runAgentTests(localCommand(ctx, root, "", "go", "test", "-count=1", "-json", mode, "./..."))
	switch {
	case err != nil:
		report.Verification = "failed"
	case report.Passed == 0:
		report.Verification = "compiled_only"
	default:
		report.Verification = "tests_passed"
	}
	return report, err
}
