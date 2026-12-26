package main

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"os"
	"slices"

	bp "github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/cmd/forest/internal/builder"
	"github.com/nuulabhq/goforest/mcp"
)

type blueprintInput struct {
	Targets  []string `json:"targets,omitempty" jsonschema:"SDKs to sync: typescript, swift, kotlin, dart or all"`
	Task     string   `json:"task,omitempty" jsonschema:"Short offline planning request. Omit to load forest.yaml."`
	Document string   `json:"document,omitempty" jsonschema:"Alternatively, a complete YAML or JSON blueprint, never SQL"`
	Base     string   `json:"base,omitempty" jsonschema:"Optional cached plan ID or imported catalog ID"`
	Database string   `json:"database,omitempty" jsonschema:"sqlite, postgres or mysql for a new plan"`
	ORM      bool     `json:"orm,omitempty" jsonschema:"Include local ORM names and types as context"`
	REST     bool     `json:"rest,omitempty"`
	GraphQL  bool     `json:"graphql,omitempty"`
	Read     []string `json:"read,omitempty" jsonschema:"Explicit Model:role:field,field grants"`
	Write    []string `json:"write,omitempty" jsonschema:"Explicit Model:role:field,field grants"`
	Include  []string `json:"include,omitempty" jsonschema:"sdk, admin, tests, factories, seed, policies, events"`
	Module   string   `json:"module,omitempty"`
}
type blueprintRef struct {
	ID      string `json:"id" jsonschema:"Cached plan ID from forest_plan"`
	Details bool   `json:"details,omitempty" jsonschema:"Include full plan on validation or SQL on diff"`
}
type blueprintApply struct {
	ID     string `json:"id"`
	Digest string `json:"digest" jsonschema:"Exact id returned by forest_plan_diff"`
}
type blueprintResult struct {
	ID        string   `json:"id"`
	Models    []string `json:"models"`
	Questions []string `json:"questions,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
	Document  string   `json:"document,omitempty"`
}

// The preceding diff already returned each path and content digest.
type blueprintReceipt struct {
	Created    int `json:"created"`
	Updated    int `json:"updated"`
	Removed    int `json:"removed"`
	Migrations int `json:"migrations"`
}

type draft struct {
	doc      *bp.Document
	cfg      builder.Config
	reviewed string
}

func (c *cliServer) blueprintTools(s *mcp.Server) {
	// The operator pins one application directory. No tool accepts paths, raw
	// database settings, provider keys or shell commands. Cached plans are bounded.
	cache := map[string]*draft{}
	var ids []string
	config := builder.Config{Root: c.root, File: builder.DefaultFile, ForestDir: c.forestDir, Save: true}
	c.sdkTools(s, config)
	store := func(d *bp.Document, cfg builder.Config) (blueprintResult, error) {
		if len(mustBlueprintJSON(d)) > bp.MaxBytes {
			return blueprintResult{}, errors.New("normalized blueprint exceeds size limit")
		}
		if len(ids) >= 12 {
			delete(cache, ids[0])
			ids = ids[1:]
		}
		id := rand.Text()
		ids = append(ids, id)
		cache[id] = &draft{doc: d, cfg: cfg}
		return blueprintResult{ID: id, Models: slices.Sorted(maps.Keys(d.Models)), Questions: d.Questions}, nil
	}
	missing := errors.New("unknown or expired plan, call forest_plan again")
	if c.schemaDialect != "" {
		type inspectRequest struct {
			Details bool `json:"details,omitempty"`
		}
		mcp.AddTool(s, "forest_schema_inspect", "Read the operator-pinned catalog, cache it as a private baseline. No table rows.", func(ctx context.Context, in inspectRequest) (blueprintResult, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			d, warnings, err := inspectBlueprint(ctx, c.schemaDialect, os.Getenv("FOREST_SCHEMA_URL"))
			if err != nil {
				return blueprintResult{}, err
			}
			if err = bp.Validate(d); err != nil {
				return blueprintResult{}, err
			}
			cfg := config
			cfg.Baseline = d
			cfg.Revision = "missing"
			out, err := store(d, cfg)
			out.Warnings = warnings
			if in.Details {
				out.Document = string(mustBlueprintJSON(d))
			}
			return out, err
		}, mcp.ReadOnly())
	}
	mcp.AddTool(s, "forest_plan", "Draft a private schema locally, submit a structured plan or extend a cached one. Returns a reusable ID without writing files.", func(ctx context.Context, in blueprintInput) (blueprintResult, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		var d *bp.Document
		var err error
		cfg := config
		if in.Task != "" && in.Document != "" {
			return blueprintResult{}, errors.New("choose task or document")
		}
		if in.Base != "" {
			base := cache[in.Base]
			if base == nil {
				return blueprintResult{}, missing
			}
			cfg = base.cfg
			d, err = bp.Decode(mustBlueprintJSON(base.doc))
		} else {
			d, cfg.Revision, err = builder.LoadRevision(c.root, cfg.File)
		}
		if err != nil {
			return blueprintResult{}, err
		}
		switch {
		case in.Document != "":
			d, err = bp.Decode([]byte(in.Document))
		case in.Task != "":
			r := builder.Request{Base: d, Task: in.Task, Database: in.Database}
			if in.ORM {
				r.Context, err = builder.ORMContext(c.root)
				if err != nil {
					return blueprintResult{}, err
				}
			}
			d, err = builder.Plan(ctx, r)
			if err == nil && r.Base == nil && (in.GraphQL || in.REST) {
				d.REST, d.GraphQL = in.REST, in.GraphQL
			}
		}
		if err != nil {
			return blueprintResult{}, err
		}
		if d == nil {
			return blueprintResult{}, errors.New("supply a task, document, imported base or forest.yaml")
		}
		if err = (&blueprintFlags{rest: in.REST, graphql: in.GraphQL, read: in.Read, write: in.Write}).options(d); err != nil {
			return blueprintResult{}, err
		}
		if in.Module != "" {
			cfg.Module = in.Module
		}
		cfg.Extras = append(slices.Clone(cfg.Extras), in.Include...)
		if len(in.Targets) > 0 {
			extras, e := builder.SDKExtras(in.Targets)
			if e != nil {
				return blueprintResult{}, e
			}
			cfg.Extras = append(cfg.Extras, extras...)
		}
		if len(cfg.Extras) > 32 || len(cfg.Module) > 256 {
			return blueprintResult{}, errors.New("too many options or module path too long")
		}
		return store(d, cfg)
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
	mcp.AddTool(s, "forest_plan_validate", "Check the normalized plan, rendering and conflicts. Request details only when needed.", func(_ context.Context, in blueprintRef) (blueprintResult, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		item := cache[in.ID]
		if item == nil {
			return blueprintResult{}, missing
		}
		p, err := builder.Prepare(item.cfg, item.doc)
		if err != nil {
			return blueprintResult{}, err
		}
		out := blueprintResult{ID: in.ID, Models: slices.Sorted(maps.Keys(item.doc.Models)), Questions: item.doc.Questions, Warnings: append(bp.Lint(item.doc), p.Blocked...)}
		if in.Details {
			out.Document = string(mustBlueprintJSON(item.doc))
		}
		return out, nil
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
	mcp.AddTool(s, "forest_plan_diff", "Preview files and migration count. Use the returned id as the build digest.", func(_ context.Context, in blueprintRef) (builder.Preview, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		item := cache[in.ID]
		if item == nil {
			return builder.Preview{}, missing
		}
		p, err := builder.Prepare(item.cfg, item.doc)
		if err == nil && len(p.Blocked) == 0 {
			item.reviewed = p.ID
		}
		if !in.Details {
			p.SQL = ""
		}
		return p, err
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
	mcp.AddTool(s, "forest_build_status", "Check the saved plan for drift or missing generated files.", func(_ context.Context, _ struct{}) (builder.Preview, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		d, err := builder.Load(c.root, config.File)
		if err != nil {
			return builder.Preview{}, err
		}
		if d == nil {
			return builder.Preview{}, nil
		}
		cfg := config
		cfg.Save = false
		p, err := builder.Prepare(cfg, d)
		p.SQL = ""
		return p, err
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
	if c.allowWrite {
		for _, name := range []string{"forest_build", "forest_sdk_sync"} {
			mcp.AddTool(s, name, "Write exactly the reviewed blueprint diff. For SDK sync request targets in forest_plan. No live migrations or execution.", func(_ context.Context, in blueprintApply) (blueprintReceipt, error) {
				c.mu.Lock()
				defer c.mu.Unlock()
				item := cache[in.ID]
				if item == nil {
					return blueprintReceipt{}, missing
				}
				p, err := builder.Prepare(item.cfg, item.doc)
				if err != nil {
					return blueprintReceipt{}, err
				}
				if item.reviewed == "" || in.Digest != item.reviewed || p.ID != in.Digest {
					return blueprintReceipt{}, errors.New("review the current forest_plan_diff before writing")
				}
				if name == "forest_sdk_sync" && !hasSDKTarget(p) {
					return blueprintReceipt{}, errors.New("specify SDK targets in forest_plan first")
				}
				if err = p.Apply(); err != nil {
					return blueprintReceipt{}, err
				}
				receipt := blueprintReceipt{Created: len(p.Create), Updated: len(p.Update), Removed: len(p.Remove), Migrations: p.Migrations}
				item.reviewed = ""
				_, item.cfg.Revision, _ = builder.LoadRevision(c.root, config.File)
				return receipt, nil
			}, mcp.OpenWorld(false))
		}
	}
	if !c.allowRun {
		return
	}
	mcp.AddTool(s, "forest_build_verify", "Run Go tests in this trusted app. May update module files.", func(ctx context.Context, _ struct{}) (testReport, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return checkBlueprint(ctx, c.root, false, c.allowWrite)
	})
	if c.allowWrite {
		mcp.AddTool(s, "forest_build_repair", "Restore missing generated files, tidy dependencies and run tests. Edited files block repair.", func(ctx context.Context, _ struct{}) (testReport, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			cfg := config
			cfg.Save = false
			if _, err := builder.Repair(cfg); err != nil {
				return testReport{}, err
			}
			return checkBlueprint(ctx, c.root, true, c.allowWrite)
		})
	}
}

func checkBlueprint(ctx context.Context, dir string, repair, allowWrite bool) (testReport, error) {
	result, err := testBlueprint(ctx, dir, repair, allowWrite)
	// Preserve bounded, structured failure details for the calling agent.
	if result.Failed > 0 {
		return result, nil
	}
	return result, err
}
