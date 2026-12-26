package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/mcp"
	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"
)

type recipeInput struct {
	Project string `json:"project,omitempty"`
	Task    string `json:"task"`
	Version string `json:"version,omitempty"`
	Budget  int    `json:"budget,omitempty"`
}
type recipeOutput struct {
	Partial    []string    `json:"partial,omitempty"`
	NextCursor string      `json:"next_cursor,omitempty"`
	Workflow   string      `json:"workflow"`
	Version    string      `json:"version"`
	Warning    string      `json:"warning,omitempty"`
	Pattern    string      `json:"pattern"`
	Guardrails []string    `json:"guardrails,omitempty"`
	Code       string      `json:"code,omitempty"`
	Preview    string      `json:"preview,omitempty"`
	Locations  []taskMatch `json:"locations,omitempty"`
	Check      string      `json:"check"`
	Truncated  bool        `json:"truncated,omitempty"`
}

func newRecipeCmd() *cobra.Command {
	var in recipeInput
	cmd := &cobra.Command{Use: "recipe <task>", Short: "Find a versioned local implementation pattern, relevant symbols and a verification command",
		Example: `  forest recipe "tenant scoped CRUD with pagination"
  forest recipe "strict JSON" --version checkout`,
		Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			in.Task = strings.Join(args, " ")
			o, err := recipe(cmd.Context(), ".", in)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(o)
		}}
	addBudget(cmd, &in.Budget)
	cmd.Flags().StringVar(&in.Version, "version", "", "Target checkout or an exact Forest version")
	return cmd
}
func (c *cliServer) registerRecipe(srv *mcp.Server) {
	mcp.AddTool(srv, "forest_recipe", "Versioned pattern and code locations. Read only.", func(ctx context.Context, in recipeInput) (recipeOutput, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		dir, err := c.projectDir(in.Project, "context")
		if err != nil {
			return recipeOutput{}, err
		}
		out, err := recipe(ctx, dir, in)
		if err == nil && out.Workflow == "inspect" {
			out.Workflow = "forest_context"
		}
		if err == nil && c.allowRun {
			out.Check = "forest_test"
		}
		return out, err
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
}

func recipe(ctx context.Context, dir string, in recipeInput) (recipeOutput, error) {
	var o recipeOutput
	if err := checkBudget(in.Budget); err != nil {
		return o, err
	}
	words, err := taskWords(in.Task)
	if err != nil {
		return o, err
	}
	has := func(keys ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return slices.Contains(keys, w) })
	}
	v, err := selectAPI(dir, in.Version)
	if err != nil {
		return o, err
	}
	o.Version, o.Warning, o.Check = v.Version, v.Warning, "forest test --agent"
	next := v.Version == checkoutAPI || semver.Compare(v.Version, "v0.6.0") >= 0
	if !next && v.Version != "v0.5.0" {
		return o, errors.New("recipes cover v0.5.0, v0.6.0 and checkout. Check older versions with forest api")
	}
	tenant := has("tenant", "multitenant", "workspace")
	existing := has("existing", "refactor")
	if tenant {
		o.Guardrails = append(o.Guardrails, "Resolve the tenant from a verified principal before decoding. Scope every store key and query to that tenant. Test missing credentials and cross-tenant access.")
	}
	switch {
	case !existing && (has("resource", "crud") || tenant && has("pag")):
		o.Pattern = "resource"
		if next {
			o.Preview = "forest generate resource Order"
			if tenant {
				o.Preview += " --tenant"
				o.Code = "order.WithTenant(verifiedTenant)"
				o.Guardrails = append(o.Guardrails, "Replace the generated order.Module() with the code below. The default denies access.")
			}
			if has("pag") {
				o.Preview += " --pagination"
			}
			o.Preview += " --validation --tests --dry-run"
			o.Guardrails = append(o.Guardrails, "Replace Order with your model name. Review the plan before removing --dry-run. Replace in-memory storage for persistence.")
		} else {
			o.Preview = "forest generate module Order --dry-run"
			o.Guardrails = append(o.Guardrails, "v0.5.0 needs explicit routes, validation, pagination and storage. The resource generator requires v0.6.0 or a verified checkout.")
		}
	case has("transaction", "atomic", "rollback"):
		o.Pattern = "transaction"
		o.Code = "err := db.Transaction(ctx, func(tx context.Context) error { return save(tx) })"
		if next {
			o.Code = "saved, err := forest.Transaction(ctx, db, save)"
		}
		o.Guardrails = append(o.Guardrails, "Use *orm.Engine and the callback context for every write. Test rollback on the second write.")
	case has("idempotent", "idempotency", "duplicate", "retry"):
		o.Pattern = "idempotency"
		if next {
			o.Code = "route.Interceptors(forest.Idempotent(service, verifiedScope))"
		}
		o.Guardrails = append(o.Guardrails, "Require an Idempotency-Key. Scope by authenticated tenant and user, use durable shared storage, and test concurrent retries. Use a unique database constraint for side effects.")
	case has("strict", "json", "validat"):
		o.Pattern = "request validation"
		if next {
			o.Code = "router.POST(\"/orders\", forest.StrictJSON(createOrder)).Pipes(forest.TrimStringsPipe())"
			o.Guardrails = append(o.Guardrails, "Use a typed func(*forest.Ctx, Input) (Order, error), exact JSON tags and required validation. Test duplicate fields, invalid input and oversized bodies.")
		} else {
			o.Guardrails = append(o.Guardrails, "v0.5.0 requires manual strict body checks. Bound the reader, verify exact keys and duplicates and reject trailing data. StrictJSON requires v0.6.0 or a verified checkout.")
		}
	case has("pag"):
		o.Pattern = "pagination"
		if next {
			o.Code = "return forest.Paginate(c, rows)"
		}
		o.Guardrails = append(o.Guardrails, "Filter by access first, then order by a stable unique key. Use ORM pagination for database collections. Test duplicate query parameters and an empty last page.")
	case existing && has("module", "provider", "service", "controller", "resource", "crud"):
		o.Pattern = "existing code"
		o.Guardrails = append(o.Guardrails, "Reuse the current routes and service. Check callers and tests before changing an exported signature.")
	case has("module", "provider", "service", "controller"):
		o.Pattern = "module"
		o.Preview = "forest generate module Order --dry-run"
		o.Guardrails = append(o.Guardrails, "Check existing services and exports. Review registration before removing --dry-run.")
	case tenant || has("auth", "guard"):
		o.Pattern = "authorization"
		if next {
			o.Code = "router.GET(\"/orders\", listOrders).Guards(requireMember)"
		}
		o.Guardrails = append(o.Guardrails, "Verify the session, then check membership and action permissions. Exercise 401, 403 and allowed requests.")
	case has("api", "http", "endpoint", "route", "router", "get", "handler"):
		o.Pattern = "http.Handler"
		o.Code = "app := forest.New(nil)\napp.Router().GET(\"/orders\", http.HandlerFunc(listOrders))\nreturn app"
		o.Guardrails = append(o.Guardrails, "Use httptest.NewRecorder and app.ServeHTTP to verify without a listening port.")
	default:
		return o, errors.New("choose HTTP, strict JSON, CRUD, authorization, pagination, module, transaction or idempotency")
	}
	if !next && o.Code == "" && o.Preview == "" {
		o.Guardrails = append(o.Guardrails, fmt.Sprintf("Check %s with forest api for %s. New root helpers require v0.6.0 or a verified checkout.", o.Pattern, v.Version))
	}
	// A local edit rarely justifies a second discovery call. Prefer an
	// available generator for new structures, and discovery for changes
	// spanning boundaries. Never execute or enable a permission here.
	o.Workflow = "go"
	switch {
	case o.Preview != "":
		o.Workflow = "generate"
	case tenant || has("existing", "refactor", "migration", "transaction", "idempotency", "retry", "atomic", "rollback"):
		o.Workflow = "inspect"
	}
	if in.Budget == 0 {
		in.Budget = 500
	}
	if v.Module != "" {
		var p projectContext
		if err := p.focus(ctx, dir, in.Task); err != nil {
			return o, err
		}
		// Continue the same ranked search with context rather than asking
		// the agent to fetch these declarations again. Preserve scan limits.
		if len(p.Matches) > 3 {
			p.Matches = p.Matches[:3]
			p.partial("matches")
		}
		for {
			p.taskCursor()
			o.Locations, o.Partial, o.NextCursor, o.Truncated = p.Matches, p.Partial, p.NextCursor, p.Truncated
			if len(o.Locations) == 0 || fits(o, in.Budget) {
				break
			}
			p.Matches = p.Matches[:len(p.Matches)-1]
			p.partial("budget")
		}
		if len(o.Locations) > 0 && o.Workflow == "inspect" {
			o.Workflow = "go"
		}
	}
	if !fits(o, in.Budget) {
		o.Truncated = true
		o.Code = ""
		if !slices.Contains(o.Partial, "budget") {
			o.Partial = append(o.Partial, "budget")
		}
	}
	return o, nil
}
