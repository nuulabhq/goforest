package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"

	bp "github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/cmd/forest/internal/builder"
	"github.com/spf13/cobra"
)

// Pin the normalized document, destination and original file (even comments).
// Applying this object never reads provider settings or invokes a planner.
func reviewPlan(file, revision string, doc *bp.Document) map[string]any {
	result := bpSummary(doc)
	result["plan"] = file
	result["base_revision"] = revision
	result["proposal"] = doc
	b, _ := json.Marshal(result)
	result["digest"] = fmt.Sprintf("%x", sha256.Sum256(b))
	result["next"] = "Review proposal and pass this output on stdin to forest plan apply --digest <digest>."
	return result
}

func newPlanApplyCmd() *cobra.Command {
	f := &blueprintFlags{}
	var digest string
	cmd := &cobra.Command{Use: "apply", Short: "Save the exact reviewed plan JSON from stdin without regenerating it", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if len(digest) != 64 {
			return errors.New("provide the reviewed --digest")
		}
		const maxReview = 8 * bp.MaxBytes
		raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), maxReview+1))
		if err != nil || len(raw) > maxReview {
			return errors.New("cannot read proposal or it exceeds 16 MiB")
		}
		var in struct {
			Proposal *bp.Document `json:"proposal"`
			Revision string       `json:"base_revision"`
			Plan     string       `json:"plan"`
		}
		if err := json.Unmarshal(raw, &in); err != nil || in.Proposal == nil || in.Plan != f.file {
			return errors.New("expected forest plan --dry-run --json output for this --plan")
		}
		expected := reviewPlan(f.file, in.Revision, in.Proposal)
		encoded, _ := json.Marshal(expected)
		var got, want any
		if digest != expected["digest"] || json.Unmarshal(raw, &got) != nil || json.Unmarshal(encoded, &want) != nil || !reflect.DeepEqual(got, want) {
			return errors.New("proposal differs from the reviewed digest")
		}
		base, revision, err := builder.LoadRevision(".", f.file)
		if err != nil {
			return err
		}
		if revision != in.Revision {
			return errors.New("saved plan changed, review a fresh proposal")
		}
		if err := builder.SaveRevision(".", f.file, in.Proposal, base, revision); err != nil {
			return err
		}
		summary := bpSummary(in.Proposal)
		summary["saved"] = f.file
		summary["digest"] = digest
		return bpPrint(cmd, f.json, summary)
	}}
	f.bind(cmd)
	cmd.Flags().StringVar(&digest, "digest", "", "SHA-256 from the reviewed preview")
	return cmd
}
