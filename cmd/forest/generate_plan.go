package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A plan exposes only affected paths and the effect on registration. Source text,
// parser diagnostics and inferred import paths stay inside the project.
type generationPlan struct {
	Files         []string `json:"files" jsonschema:"New files relative to the project root in generation order"`
	ReusedService string   `json:"reused_service,omitempty" jsonschema:"Existing service type declaration file, left unchanged"`
	Registration  string   `json:"registration" jsonschema:"automatic edits main.go, already_registered leaves it intact, manual requires user action, skipped honors no_register, console uses the new command file, none for other generators"`
	Guidance      string   `json:"guidance,omitempty"`
	Warning       string   `json:"warning,omitempty"`
}

func (p generationPlan) printFiles(out io.Writer, prefix string) {
	if p.Guidance != "" {
		fmt.Fprintln(out, "  "+p.Guidance)
	}
	if p.ReusedService != "" {
		fmt.Fprintf(out, "  %sREUSE %s\n", prefix, p.ReusedService)
	}
	for _, path := range p.Files {
		fmt.Fprintf(out, "  %sCREATE %s\n", prefix, path)
	}
}

func (p generationPlan) print(out io.Writer) {
	p.printFiles(out, "WOULD ")
	switch p.Registration {
	case "automatic":
		fmt.Fprintln(out, "  WOULD REGISTER main.go")
	case "already_registered":
		fmt.Fprintln(out, "  ALREADY REGISTERED main.go")
	case "manual":
		fmt.Fprintf(out, "  %s\n", p.Warning)
	case "skipped":
		fmt.Fprintln(out, "  SKIP registration (--no-register)")
	case "console":
		fmt.Fprintln(out, "  WOULD REGISTER in the application console")
	}
}

func previewGeneration(project, baseDir, kind, name string, noRegister bool, options resourceOptions) (generationPlan, error) {
	var plan generationPlan
	root, err := os.OpenRoot(project)
	if err != nil {
		return plan, errors.New("cannot open project")
	}
	defer root.Close()
	if filepath.IsAbs(baseDir) {
		abs, err := filepath.Abs(project)
		if err != nil {
			return plan, errors.New("cannot resolve project directory")
		}
		baseDir, err = filepath.Rel(abs, baseDir)
		if err != nil {
			return plan, errors.New("cannot resolve target directory")
		}
	}
	if err := checkGeneratorPaths(root, baseDir, name); err != nil {
		return plan, err
	}
	read := func(path string) ([]byte, error) { return previewSource(root, path) }
	if kind == "command" {
		files, err := commandFiles(name, read)
		if err != nil {
			return plan, err
		}
		paths := slices.Sorted(maps.Keys(files))
		if err := checkNewFiles(".", paths, root.Lstat); err != nil {
			return plan, err
		}
		return generationPlan{Files: paths, Registration: "console"}, nil
	}
	resource, err := renderResource(baseDir, kind, name, root, options)
	if err != nil {
		return plan, err
	}
	if err := checkNewFiles(resource.dir, slices.Sorted(maps.Keys(resource.files)), root.Lstat); err != nil {
		return plan, err
	}
	plan = resource.plan
	if !registersModule(kind) {
		return plan, nil
	}
	if noRegister {
		plan.Registration = "skipped"
		return plan, nil
	}
	pkg := filepath.Base(resource.dir)
	mod, modErr := read("go.mod")
	src, srcErr := read("main.go")
	edit, err := registrationEdit(mod, src, resource.dir, pkg)
	switch {
	case modErr != nil || srcErr != nil || err != nil:
		plan.Registration = "manual"
		plan.Warning = fmt.Sprintf("Register %s.Module() manually. Automatic registration needs a readable go.mod and one forest.New call with nil or an inline module list in main.go.", pkg)
	case edit == nil:
		plan.Registration = "already_registered"
	default:
		plan.Registration = "automatic"
	}
	return plan, nil
}

// The preview never calls a writer, changes the working directory, or runs a
// child process. Resolve its bounded reads through the selected project root.
func previewSource(root *os.Root, path string) ([]byte, error) {
	if !regularPath(root, path) {
		return nil, errors.New("generation requires regular Go source files")
	}
	var p projectContext
	if data := p.source(root, path); data != nil {
		return data, nil
	}
	return nil, errors.New("cannot inspect project source, use readable files up to 256 KiB")
}

func generatorEntries(root *os.Root, path string) ([]os.DirEntry, error) {
	dir, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(1025)
	if (err != nil && !errors.Is(err, io.EOF)) || len(entries) > 1024 {
		return nil, errors.New("cannot inspect package, use readable directories with at most 1024 entries")
	}
	for _, entry := range entries {
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return nil, errors.New("generation requires ordinary files and directories in the target package")
		}
	}
	return entries, nil
}

func checkGeneratorPaths(root *os.Root, baseDir, name string) error {
	if !filepath.IsLocal(baseDir) {
		return errors.New("choose a target directory inside the project")
	}
	for _, path := range []string{"main.go", "go.mod"} {
		info, err := root.Lstat(path)
		if !os.IsNotExist(err) && (err != nil || !info.Mode().IsRegular()) {
			return errors.New("generation requires regular main.go and go.mod files")
		}
	}
	target := filepath.Join(baseDir, strings.ToLower(sanitizeIdent(name)))
	path := "."
	for _, part := range strings.Split(target, string(filepath.Separator)) {
		path = filepath.Join(path, part)
		info, err := root.Lstat(path)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || !info.IsDir() {
			return errors.New("generation requires ordinary target directories without symlinks")
		}
	}
	_, err := generatorEntries(root, target)
	return err
}
