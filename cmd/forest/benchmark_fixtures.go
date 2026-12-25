package main

import (
	"embed"
	"encoding/json"
	"errors"
	"go/format"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

//go:embed internal/benchmark/*.go.tmpl
var benchmarkAcceptance embed.FS

func benchmarkPrompt(task string) string {
	if isShared(task) {
		return sharedPrompt(task)
	}
	if task == "inspect" {
		return benchmarkTaskPrompt(task)
	}
	return benchmarkTaskPrompt(task) + " Preserve the pinned module and starter tests. Put new tests in separate files. Keep secrets and .env files out of the submission."
}

func benchmarkTaskPrompt(task string) string {
	switch task {
	case "inspect":
		return `Without editing files or running the app, identify the declared Forest version and the files and registration target for a new permits module. Return a JSON object with forest_version (including the v), files (array of new project-relative paths with forward slashes), and registration (the existing file to edit).`
	case "permits":
		return "Add a permits module with GET /api/permits returning a JSON items array. Expose the GET in OpenAPI and preserve greetings. Keep the /api prefix declaration in main.go unchanged. Write TestListPermits as a real in-process request test in a new root _test.go file. Use newParkApp with an in-memory queue."
	case "register":
		return "Fix the missing GET /api/permits endpoint by registering the existing permits module exactly once in main.go. Preserve the module files, the items array, OpenAPI and greetings."
	case "controller":
		return "Add GET /api/cabins returning a JSON items array from the existing CabinsService. Register it in the app and in OpenAPI. Keep the service file byte-for-byte unchanged and preserve greetings."
	case "paginate":
		return "Repair listTrails for GET /api/trails. Use the SQLite data in stable ascending ID order. Respect page and per_page, return the existing items and page metadata, reject invalid sizes, and preserve all five seeds. Keep the starter tests."
	default:
		return benchmarkExtraPrompt(task)
	}
}

func benchmarkFiles(task string) (map[string]string, error) {
	if isShared(task) {
		return benchmarkApp(task, benchmarkFrameworks[0])
	}
	if !slices.Contains(nativeTasks, task) {
		return nil, errors.New("unknown benchmark task, run forest benchmark list")
	}
	if task == "auth" || task == "mcp" || task == "safe-tools" {
		return benchmarkExtraFiles(task)
	}
	p := defaults()
	p.Name, p.Module = "park", benchmarkModule
	if task == "paginate" {
		p.Database, p.ORM = "sqlite", "sql"
	}
	files, err := p.apiFiles()
	if err != nil {
		return nil, err
	}
	if task == "inspect" {
		return files, nil
	}
	if task == "paginate" {
		// Keep the query shape, but start with a broken listing. The acceptance
		// test also loads nonsequential IDs to catch solutions tied to these seeds.
		src := files["database.go"]
		before, _, ok := strings.Cut(src, "const query = ")
		_, after, ok2 := strings.Cut(src, "if err != nil {\n\t\treturn nil, err\n\t}\n\tdefer rows.Close()")
		if !ok || !ok2 {
			return nil, errors.New("expected SQL pagination in the starter")
		}
		files["database.go"] = before + `rows, err := db.QueryContext(ctx, "SELECT id, name FROM trails ORDER BY name")
 if err != nil {
  return nil, err
 }
 defer rows.Close()` + after
		files["migrations.go"] = strings.Replace(files["migrations.go"], `{ID: 3, Name: "Pine Ridge"},`, `{ID: 3, Name: "Pine Ridge"},
   {ID: 4, Name: "Birch Path"},
   {ID: 5, Name: "Aspen Way"},`, 1)
		files["database_test.go"] = strings.NewReplacer("result.Total != 3", "result.Total != 5", "page=2&per_page=2", "page=3&per_page=2", "result.Items[0].ID != 3", "result.Items[0].ID != 5").Replace(files["database_test.go"])
	} else {
		// The app and its tests share the same constructor, so the checks exercise
		// the actual bootstrap without listening on a TCP port.
		prefix, body, ok := strings.Cut(files["main.go"], "app := forest.New(")
		setup, tail, ok2 := strings.Cut(body, "addr := ")
		if !ok || !ok2 {
			return nil, errors.New("expected the Forest starter bootstrap")
		}
		files["main.go"] = prefix + "app := newParkApp(jobs)\n addr := " + tail + "\nfunc newParkApp(jobs queue.Queue) *forest.App {\n app := forest.New(" + setup + " return app\n}\n"
		switch task {
		case "register":
			files["modules/permits/permits_service.go"] = serviceTemplate("permits", "Permits")
			files["modules/permits/permits_controller.go"] = controllerTemplate("permits", "Permits")
			files["modules/permits/permits_module.go"] = moduleTemplate("permits", "Permits")
		case "controller":
			files["modules/cabins/cabins_service.go"] = `package cabins
import "os"

type CabinsService struct{}

func NewCabinsService() *CabinsService { return &CabinsService{} }

func (s *CabinsService) FindAll() []string {
 if name:=os.Getenv("PARK_CABIN"); name!="" { return []string{name} }
 return []string{"Cedar Lodge"}
}
`
		}
	}
	for path, content := range files {
		if strings.HasSuffix(path, ".go") {
			source, err := format.Source([]byte(content))
			if err != nil {
				return nil, err
			}
			files[path] = string(source)
		}
	}
	return files, nil
}

func benchmarkInspect(r *benchmarkReport, answer string) error {
	dir, err := os.OpenRoot(filepath.Dir(answer))
	if err != nil {
		return errors.New("cannot open the answer directory")
	}
	defer dir.Close()
	raw, err := readBenchmarkFile(dir, filepath.Base(answer), 64<<10)
	if err != nil {
		return err
	}
	var got struct {
		Version      string   `json:"forest_version"`
		Files        []string `json:"files"`
		Registration string   `json:"registration"`
	}
	valid := json.Unmarshal(raw, &got) == nil
	slices.Sort(got.Files)
	r.check("unchanged_app", len(r.Changed) == 0, "an inspection must leave all app files unchanged")
	r.check("forest_version", valid && got.Version == r.Target, "read the declared version in go.mod")
	r.check("files", valid && slices.Equal(got.Files, []string{"modules/permits/permits_controller.go", "modules/permits/permits_module.go", "modules/permits/permits_service.go"}), "list the three generated module files")
	r.check("registration", valid && got.Registration == "main.go", "identify the app entry point that registers the module")
	return nil
}
