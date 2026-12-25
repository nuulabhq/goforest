package main

import _ "embed"

//go:embed templates/console/console.go.tmpl
var consoleSource string

//go:embed templates/console/jobs.go.tmpl
var jobsSource string

//go:embed templates/console/scheduler.go.tmpl
var schedulerSource string

//go:embed templates/console/console_test.go.tmpl
var consoleTestSource string

func consoleStarterFiles() map[string]string {
	return map[string]string{
		"console.go":      consoleSource,
		"jobs.go":         jobsSource,
		"scheduler.go":    schedulerSource,
		"console_test.go": consoleTestSource,
	}
}
