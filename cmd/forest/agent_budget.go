package main

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/spf13/cobra"
)

// The portable offline budget is an estimate, measured on the compact JSON
// payload. It excludes protocol envelopes, tool schemas and model-specific
// framing. Drop complete records only. Safety findings and cursors win.
func addBudget(cmd *cobra.Command, n *int) {
	cmd.Flags().IntVar(n, "budget", 0, "Target compact JSON tokens (3 bytes each, 0 for default). Safety findings always remain.")
}
func checkBudget(n int) error {
	if n < 0 || n > 1000000 {
		return errors.New("budget must be between 0 and 1000000")
	}
	return nil
}
func fits(v any, n int) bool {
	if n == 0 {
		return true
	}
	b, err := json.Marshal(v)
	return err == nil && len(b) <= n*3
}
func (o *apiOutput) limit(in apiInput) {
	if fits(o, in.Budget) {
		return
	}
	o.Truncated = true
	o.Implementation = nil
	for i := len(o.Results) - 1; i >= 0 && !fits(o, in.Budget); i-- {
		r := &o.Results[i]
		if r.Doc != "" || r.Example != nil {
			r.Doc = ""
			r.Example = nil
			r.Truncated = true
		}
	}
	for len(o.Results) > 0 && !fits(o, in.Budget) {
		o.Results = o.Results[:len(o.Results)-1]
		// Offset zero is not a continuation. A budget that cannot fit the first
		// declaration requires a larger budget, never a loop on the same page.
		if len(o.Results) == 0 {
			o.NextOffset = 0
		} else {
			o.NextOffset = in.Offset + len(o.Results)
		}
	}
}
func (r *doctorReport) limit(n int) {
	if fits(r, n) {
		return
	}
	r.Truncated = true
	// Preserve every code, location, message, fix and status for errors,
	// credentials and auth checks, even for a very small requested budget.
	for i := range r.Diagnostics {
		d := &r.Diagnostics[i]
		if d.Severity == "error" || strings.HasPrefix(d.Code, "config.") || strings.HasPrefix(d.Code, "security.") {
			continue
		}
		d.Evidence = ""
		d.Check = ""
		if fits(r, n) {
			return
		}
	}
	for i := len(r.Diagnostics) - 1; i >= 0 && !fits(r, n); i-- {
		d := r.Diagnostics[i]
		if d.Severity == "warning" && !strings.HasPrefix(d.Code, "config.") && !strings.HasPrefix(d.Code, "security.") {
			r.Diagnostics = append(r.Diagnostics[:i], r.Diagnostics[i+1:]...)
		}
	}
}
func (p *projectContext) limit(n int) {
	if fits(p, n) {
		return
	}
	p.partial("budget")
	for _, list := range []*[]string{&p.Files, &p.InternalPackages, &p.Modules, &p.Features, &p.Commands} {
		for len(*list) > 0 && !fits(p, n) {
			*list = (*list)[:len(*list)-1]
		}
	}
	for len(p.Matches) > 0 && !fits(p, n) {
		p.Matches = p.Matches[:len(p.Matches)-1]
		p.taskCursor()
	}
	for len(p.Locations) > 0 && !fits(p, n) {
		p.Locations = p.Locations[:len(p.Locations)-1]
		p.taskCursor()
	}
	// Never lose a changed/removed path as a cursor advances.
}
