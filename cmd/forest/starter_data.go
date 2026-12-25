package main

import (
	"bytes"
	"embed"
	"fmt"
	"text/template"
)

//go:embed templates/data/*.tmpl
var dataTemplates embed.FS

func dataStarterFiles(database, ormMode string) (map[string]string, error) {
	if database == "" || database == "none" {
		return nil, nil
	}
	options := struct {
		Database string
		Dialect  string
		SQL      bool
	}{Database: database, SQL: ormMode == "sql"}
	if ormMode != "" && ormMode != "forest" && ormMode != "sql" {
		return nil, fmt.Errorf("unknown ORM %q", ormMode)
	}
	names := []string{"database.go", "migrations.go"}
	switch database {
	case "sqlite":
		options.Dialect = "SQLiteDialect"
		names = append(names, "database_test.go")
	case "postgres":
		options.Dialect = "PostgresDialect"
	case "mysql":
		options.Dialect = "MySQLDialect"
	default:
		return nil, fmt.Errorf("unknown database %q", database)
	}
	files := make(map[string]string, len(names))
	for _, name := range names {
		tmpl, err := template.ParseFS(dataTemplates, "templates/data/"+name+".tmpl")
		if err != nil {
			return nil, err
		}
		var source bytes.Buffer
		if err := tmpl.Execute(&source, options); err != nil {
			return nil, err
		}
		files[name] = source.String()
	}
	return files, nil
}
