package main

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

//go:embed templates/resource/*.tmpl
var crudTemplates embed.FS

type resourceOptions struct {
	Tenant     bool `json:"tenant,omitempty" jsonschema:"Resource only. Require an authenticated tenant"`
	Pagination bool `json:"pagination,omitempty" jsonschema:"Resource only. Page the list endpoint"`
	Validation bool `json:"validation,omitempty" jsonschema:"Resource only. Require a nonblank name"`
	Tests      bool `json:"tests,omitempty" jsonschema:"Resource only. Generate in-process HTTP tests"`
}

func (o resourceOptions) validate(kind string) error {
	if kind != "resource" && o != (resourceOptions{}) {
		return errors.New("--tenant, --pagination, --validation and --tests require generate resource")
	}
	return nil
}

// Use the declared dependency and applicable replacement, never read the
// replacement destination or execute project code during a preview.
func checkResourceVersion(root *os.Root) error {
	if root == nil {
		return errors.New("choose a target directory inside the project")
	}
	data, err := previewSource(root, "go.mod")
	if err != nil {
		return errors.New("run generate resource at the project root with a regular go.mod")
	}
	mod, err := modfile.Parse("go.mod", data, nil)
	if err != nil || mod.Module == nil {
		return errors.New("check your module declaration in go.mod before generating a resource")
	}
	if mod.Module.Mod.Path == frameworkPath {
		return nil
	}
	version := ""
	for _, r := range mod.Require {
		if r.Mod.Path == frameworkPath {
			version = r.Mod.Version
			break
		}
	}
	if version == "" {
		return errors.New("add a Forest dependency to go.mod before generating a resource")
	}
	var replacement *modfile.Replace
	for _, r := range mod.Replace {
		if r.Old.Path != frameworkPath {
			continue
		}
		if r.Old.Version == version {
			replacement = r
			break
		}
		if r.Old.Version == "" {
			replacement = r
		}
	}
	if replacement != nil {
		if replacement.New.Version == "" {
			// A local checkout may contain the development APIs.
			return nil
		}
		version = replacement.New.Version
	}
	if semver.Compare(version, "v0.6.0") < 0 {
		return errors.New("generate resource needs Forest v0.6.0 or a current checkout. For local development run go mod edit -replace=github.com/nuulabhq/goforest=/absolute/path/to/checkout")
	}
	return nil
}

func renderCRUD(root *os.Root, dir, pkg, name string, options resourceOptions) (*resourceFiles, error) {
	if err := checkResourceVersion(root); err != nil {
		return nil, err
	}
	if name == "Module" || (options.Tenant && name == "WithTenant") {
		return nil, errors.New("choose a resource name distinct from its module factory")
	}
	symbols := map[string]ast.Node{
		"Module": nil, name: nil, name + "Input": nil, name + "Controller": nil, name + "Store": nil,
	}
	if options.Tenant {
		symbols["WithTenant"] = nil
	}
	if err := scanFeaturePackage(root, dir, pkg, token.NewFileSet(), symbols); err != nil {
		return nil, err
	}
	for _, existing := range symbols {
		if existing != nil {
			return nil, fmt.Errorf("a resource declaration already exists in %s", dir)
		}
	}
	collection := "/" + pkg
	if !strings.HasSuffix(collection, "s") {
		collection += "s"
	}
	args := struct {
		resourceOptions
		Package, Name, Collection string
	}{options, pkg, name, collection}
	resource := &resourceFiles{dir: dir, files: map[string]string{}}
	resource.plan.Guidance = "In-memory CRUD at " + collection + " without authentication. Add your access policy before deployment."
	if options.Tenant {
		resource.plan.Guidance = fmt.Sprintf("In-memory CRUD at /tenants/:tenant%s. %s.Module() denies all requests until you use %s.WithTenant(verifiedTenant).", collection, pkg, pkg)
	}
	templates := []string{"resource.go"}
	if options.Tests {
		templates = append(templates, "resource_test.go")
	}
	for _, suffix := range templates {
		tmpl, err := template.ParseFS(crudTemplates, "templates/resource/"+suffix+".tmpl")
		if err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, args); err != nil {
			return nil, err
		}
		src, err := format.Source(buf.Bytes())
		if err != nil {
			return nil, fmt.Errorf("format resource template %s: %w", suffix, err)
		}
		filename := pkg + "_" + suffix
		resource.files[filename] = string(src)
		resource.plan.Files = append(resource.plan.Files, filepath.Join(dir, filename))
	}
	return resource, nil
}
