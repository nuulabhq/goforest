package main

import (
	"fmt"
	"go/format"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/version"
)

// These dependencies belong only to the prepared applications. The CLI
// neither imports them nor asks a proxy to resolve a floating version.
type benchmarkFramework struct {
	Name    string `json:"framework"`
	Module  string `json:"module"`
	Version string `json:"version"`
}

var benchmarkFrameworks = []benchmarkFramework{
	{"forest", frameworkPath, "v" + version.Dependency()},
	{"gin", "github.com/gin-gonic/gin", "v1.12.0"},
	{"fiber", "github.com/gofiber/fiber/v3", "v3.8.0"},
	{"echo", "github.com/labstack/echo/v5", "v5.5.0"},
	{"chi", "github.com/go-chi/chi/v5", "v5.5.0"},
}

func findFramework(name string) (benchmarkFramework, error) {
	for _, f := range benchmarkFrameworks {
		if f.Name == name {
			return f, nil
		}
	}
	return benchmarkFramework{}, fmt.Errorf("unknown framework, use forest, gin, fiber, echo or chi")
}

var sharedTasks = []string{"endpoint", "tenant-auth", "migrations", "workflow", "refactor"}

func isShared(task string) bool { return slices.Contains(sharedTasks, task) }

func benchmarkSuite(task string) string {
	if isShared(task) {
		return "shared"
	}
	return "forest"
}

func sharedPrompt(task string) string {
	var prompt string
	switch task {
	case "endpoint":
		prompt = `Implement mount in task.go using this app's router. Register POST /v1/trails/{trail}/visits with a dynamic trail segment. Check X-Ranger against the supplied authorized function before decoding the body (401 if denied). Require a JSON object with integer "party" from 1 to 6, reject malformed, missing, wrong-type, out-of-range or trailing data with 400. Call recordVisit exactly once on valid input only, passing the trail and party. Return its receipt as JSON with status 201. Keep GET /health working. Add a root TestSubmitVisit using the provided request helper that fails when mount is disconnected. Leave visits.go unchanged.`
	case "tenant-auth":
		prompt = `Enforce tenant isolation in handleTask for GET and DELETE /v1/tenants/{tenant}/permits/{id}. Authenticate the full Authorization header using lookupSession. Invalid or missing credentials get 401. Never trust tenant or role headers. A mismatched tenant, an absent permit or a permit owned by another tenant gets 404. A viewer may read only their own tenant's permits (200 JSON Permit) and gets 403 for deleting an existing permit there. Only an admin may delete within their tenant (204, empty body). Denied requests must leave all data untouched. Keep store.go unchanged.`
	case "migrations":
		prompt = `Implement migrateTrails in task.go. Upgrade the supplied SQLite v1 data to the v2 schema documented there, preserving IDs and names. Normalize park codes, convert km to metres, enforce database constraints and update user_version in one transaction. Run the optional verification hook before commit. Roll back on any error, allow a corrected retry and make v2 a no-op. Reject unknown versions. POST /v1/task accepts {"trails":[{"id":7,"park":" Pine ","name":"Loop","km":3}]} and must return 200 with version 2 and converted trails ordered by ID, or 422 for invalid data. Keep the supplied handler and function signature.`
	case "workflow":
		prompt = `Implement enqueue, dispatch and consume in task.go for the two SQLite stores. Use a transactional outbox, deliver the oldest pending booking first and make consumer side effects idempotent. Obey the contracts in task.go across service restarts, duplicate requests, transient errors and lost acknowledgements. Never drop failed events or double-count seats. POST /v1/task accepts {"bookings":[{"id":"cedar","seats":2}]}. The supplied handler simulates one lost acknowledgement. Return 200 with the correct totals and attempt count, or 409 when an ID is reused with different seats. Keep the supplied handler, schemas and signatures. Use local stores only.`
	case "refactor":
		prompt = `Unify the separate web and worker pricing calculations. Implement pricing.Quote(cents, quantity int) (int, error) in internal/pricing, and make both booking.Total and settlement.Charge delegate to it with unchanged public signatures, arguments, returned amount and errors. Unit price must be 1..1000000 cents and quantity 1..100. Invalid input returns 0 and an error. Apply a 15% discount to the entire order at quantity 5 or more, rounding the final amount to nearest cent with half cents rounded up. Preserve both callers' contracts and POST /v1/task accepting {"cents":101,"quantity":5}, responding with JSON {"total":429} or status 400 for invalid input. Keep the HTTP adapter in task.go unchanged. Put the pricing implementation in internal/pricing/quote.go.`
	}
	return prompt + " Keep the pinned dependencies, main.go and supplied tests intact. Add tests in separate files. Do not include credentials or .env files."
}

func benchmarkApp(task string, f benchmarkFramework) (map[string]string, error) {
	if !isShared(task) {
		if f.Name != "forest" {
			return nil, fmt.Errorf("this task is Forest-specific, use benchmark list --framework %s for comparable tasks", f.Name)
		}
		return benchmarkFiles(task)
	}
	mod := fmt.Sprintf("module %s\n\ngo 1.26.0\n\nrequire %s %s\n", benchmarkModule, f.Module, f.Version)
	if task == "workflow" || task == "migrations" {
		mod += "require modernc.org/sqlite v1.64.0\n"
	}
	files := map[string]string{
		"go.mod":    mod,
		"README.md": "# Park service\n\n" + sharedPrompt(task) + "\n\nRun `go mod tidy` and `go test ./...` here. Use the provided `request(method, path, body, headers)` test helper for in-process requests. The service starts on localhost port 8080 with `go run .`.\n",
	}
	parts := map[string]string{"main.go": "app_" + f.Name, "request_test.go": "request"}
	switch task {
	case "endpoint":
		parts["visits.go"] = "visits"
		files["task.go"] = fmt.Sprintf("package main\nimport %q\nfunc mount(router %s) {}\n", f.Module, benchmarkRouterType(f.Name))
	case "tenant-auth":
		parts["store.go"] = "store"
		parts["task.go"] = "tenant-auth_starter"
	case "refactor":
		parts["task.go"] = "refactor_starter"
		parts["internal/booking/booking.go"] = "booking"
		parts["internal/settlement/settlement.go"] = "settlement"
		parts["internal/pricing/quote.go"] = "quote"
	default:
		parts["task.go"] = task + "_starter"
	}
	for path, name := range parts {
		data, err := benchmarkAcceptance.ReadFile("internal/benchmark/" + name + ".go.tmpl")
		if err != nil {
			return nil, err
		}
		content := string(data)
		if path == "main.go" {
			content = strings.Replace(content, "// MOUNT", benchmarkMount(task, f.Name), 1)
		}
		files[path] = content
	}
	for path, body := range files {
		if strings.HasSuffix(path, ".go") {
			src, err := format.Source([]byte(body))
			if err != nil {
				return nil, fmt.Errorf("invalid %s starter %s: %w", task, path, err)
			}
			files[path] = string(src)
		}
	}
	return files, nil
}

func benchmarkRouterType(name string) string {
	switch name {
	case "forest":
		return "*forest.Router"
	case "gin":
		return "*gin.Engine"
	case "echo":
		return "*echo.Echo"
	case "fiber":
		return "*fiber.App"
	default:
		return "chi.Router"
	}
}

func benchmarkMount(task, name string) string {
	if task == "endpoint" {
		return "mount(router)"
	}
	if name == "fiber" && (task == "migrations" || task == "workflow") {
		return `// database/sql can observe cancellation after the handler returns.
		// Use Fiber's user context, which outlives its pooled request.
		router.Post("/v1/task", adaptor.HTTPHandlerWithContext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, ok := adaptor.LocalContextFromHTTPRequest(r)
			if !ok {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			handleTask(w, r.WithContext(ctx))
		})))`
	}
	register := func(method, path string) string {
		if name == "fiber" || name == "chi" {
			method = method[:1] + strings.ToLower(method[1:])
		}
		return fmt.Sprintf("router.%s(%q, wrap(handleTask))", method, path)
	}
	if task != "tenant-auth" {
		return register("POST", "/v1/task")
	}
	path := "/v1/tenants/:tenant/permits/:id"
	if name == "chi" {
		path = "/v1/tenants/{tenant}/permits/{id}"
	}
	return register("GET", path) + "\n" + register("DELETE", path)
}
