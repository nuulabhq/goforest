# Typed configuration

Load a trail service’s settings from files and the process environment, then reject invalid values before accepting requests.

## Decide which values can change

Each park runs the same service on a different port. The service also needs a time limit for reading trail conditions and a choice between opening reservations and showing them in read-only mode. Define the three settings together. A constructor can accept one pointer to that configuration and work with an integer, a duration and a validated mode throughout its lifetime.

[config.Load](/reference/config#Load) reads a snapshot each time you call it. Existing instances keep their values when files or environment variables change. Keep loading at a clearly defined point in startup so the web handlers and workers see the same settings.

## Load settings before starting HTTP

Put the configuration beside the code that creates the server. This startup function refuses to start if the mode is missing, a duration cannot be parsed or the port is out of range. The caller can log the returned error and exit.

```go
package example

import (
	"fmt"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/config"
)

type Settings struct {
	Port    int           `env:"PORT" default:"8080" validate:"min=1,max=65535"`
	Timeout time.Duration `env:"TIMEOUT" default:"2s"`
	Mode    string        `env:"MODE" required:"true" validate:"oneof=open readonly"`
}

func Serve() error {
	cfg, err := config.Load[Settings](config.Options{
		Prefix: "PARK_", EnvFiles: []string{"park.env"},
	})
	if err != nil {
		return fmt.Errorf("park settings: %w", err)
	}
	app := forest.New(nil)
	app.Router().GET("/mode", func(c *forest.Ctx) error {
		return c.OK(map[string]string{"mode": cfg.Mode})
	})
	return app.Listen(fmt.Sprintf("127.0.0.1:%d", cfg.Port))
}
```

Call `Serve` from your entry point. To try both sources, put `PARK_MODE=open` and `PARK_PORT=8081` on separate lines in `park.env` and start the application with a process override.

```bash
PARK_MODE=readonly go run .
# In a second terminal
curl -sS http://127.0.0.1:8081/mode
# {"mode":"readonly"}
```

Try `PARK_TIMEOUT=soon` next. The application should fail during configuration loading, before an HTTP listener opens. A valid duration still needs to be passed to the client that uses it. Declaring the field alone does not set a network timeout.

## Prove which source wins

Place this test in `configuration_test.go` in a Go package that depends on Forest. Run `go test -run '^TestParkConfiguration$' -v`. The test writes a temporary environment file and sets two process values. Go restores those variables when the test exits. Keep this test out of parallel test groups because the process environment is shared.

```go
package example_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/config"
)

func TestParkConfiguration(t *testing.T) {
	type Settings struct {
		Port    int           `env:"PORT" default:"8080"`
		Timeout time.Duration `env:"TIMEOUT" default:"2s"`
		Mode    string        `env:"MODE" required:"true" validate:"oneof=open readonly"`
	}
	path := filepath.Join(t.TempDir(), "park.env")
	data := "DEMO_PARK_PORT=8081\nDEMO_PARK_TIMEOUT=750ms\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEMO_PARK_PORT", "9080")
	t.Setenv("DEMO_PARK_MODE", "readonly")
	t.Setenv("DEMO_PARK_TIMEOUT", "750ms")

	opts := config.Options{Prefix: "DEMO_PARK_", EnvFiles: []string{path}}
	cfg, err := config.Load[Settings](opts)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 9080 || cfg.Mode != "readonly" || cfg.Timeout != 750*time.Millisecond {
		t.Fatalf("unexpected settings %+v", cfg)
	}

	opts.OverrideEnv = true
	local, err := config.Load[Settings](opts)
	if err != nil || local.Port != 8081 {
		t.Fatalf("file priority produced %+v, %v", local, err)
	}
	t.Setenv("DEMO_PARK_MODE", "maybe")
	_, err = config.Load[Settings](opts)
	if err == nil || !strings.Contains(err.Error(), "config: validation failed") {
		t.Fatalf("expected invalid mode, got %v", err)
	}
}
```

The first load picks port 9080. The second prefers the file’s 8081 and still picks up the mode from the process because the file omits it. The final load rejects `maybe`. Setting `OverrideEnv` changes lookup priority within this load. It leaves the process environment intact.

## Layer the files deliberately

| Source | How Forest reads it | Detail to check |
| --- | --- | --- |
| Process | Looks up the prefix plus the field’s `env` name | A present empty value and an absent variable can behave differently. |
| Environment files | Merges `EnvFiles` in order, with later entries winning | Missing environment files are skipped. |
| Structured files | Decodes each path in `Files` into the same struct | A `.json` extension selects JSON. Other extensions use YAML. |
| Field defaults | Applies `default` to a zero-valued field when an environment value is absent or empty | A YAML value of `0` or `false` can be replaced by a default. |

Calling `config.Load[Settings]()` includes `.env`. Supplying any [Options](/reference/config#Options) makes the file list explicit. To set a prefix and still load the conventional file, pass `EnvFiles: []string{".env"}` alongside the prefix. The `RequiredFiles` flag covers structured files. Enforce essential settings independently with validation.

Environment file values can reference other values with `${NAME}` or provide a fallback with `${NAME:-fallback}`. Set `DisableExpand` when the target should receive those characters literally. Check the full variable name in the file because the prefix is applied during lookup. For a duration, supply a unit such as `500ms`. Numbers without units can produce a parsing error.

## Share configuration with a feature

Import [config.Module](/reference/config#Module) with the same options to register a global provider for `*Settings`. For a feature with its own configuration type, `config.RegisterAs[BookingSettings]("booking")` creates a module named `config:booking` and infers the prefix `BOOKING_`. A prefix you supply takes precedence. Use distinct configuration types so constructors can request exactly the feature settings they need.

If a feature flag decides whether to import a module, [ConditionalModule](/reference/config#ConditionalModule) reads the process environment directly. A value that only appears in an environment file will not enable that import. To branch on a typed value you already loaded, use [ConditionalWhen](/reference/config#ConditionalWhen).

## Diagnose startup errors

A `config: field Timeout (TIMEOUT)` error points to parsing. Check the units and selected source. A `config: validation failed` error means binding reached struct validation. A required tag catches a missing value for a zero-valued field. Use a validation rule too when an explicitly empty string would be invalid. Log the offending field name without dumping the full configuration.

Run the repository’s file layering and module tests from the Forest root.

```bash
go test -count=1 -v ./config -run '^Test(LoadFromEnvFileAndProcessEnv|YAMLExpansionRegisterAsAndConditionalModule)$'
```

See the module imports in the [starter application](/examples/starter) for a place to register settings alongside the [cache](/docs/batteries-ecosystem/cache) and [event bus](/docs/batteries-ecosystem/events).
