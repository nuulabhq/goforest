package builder

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	bp "github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/generate"
)

var nativeExtras = []string{"sdk-swift", "sdk-kotlin", "sdk-dart"}

// SDKExtras preserves previously generated clients and always emits the
// portable schema alongside a language-specific package.
func SDKExtras(targets []string) ([]string, error) {
	extras := []string{"sdk"}
	for _, target := range targets {
		switch target {
		case "all":
			extras = append(extras, nativeExtras...)
		case "javascript", "typescript", "js", "ts":
		case "swift", "kotlin", "dart":
			extras = append(extras, "sdk-"+target)
		default:
			return nil, fmt.Errorf("unknown SDK target %q", target)
		}
	}
	slices.Sort(extras)
	return slices.Compact(extras), nil
}

type SDKReport struct {
	Revision string                   `json:"revision"`
	Targets  []string                 `json:"targets"`
	Current  bool                     `json:"current"`
	Changes  generate.ContractChanges `json:"changes"`
	Drift    []string                 `json:"drift,omitempty"`
	Blocked  []string                 `json:"blocked,omitempty"`
}

func SDKStatus(cfg Config, doc *bp.Document) (SDKReport, error) {
	root, err := os.OpenRoot(cfg.Root)
	if err != nil {
		return SDKReport{}, err
	}
	defer root.Close()
	m, _, err := loadManifest(root)
	if err != nil {
		return SDKReport{}, err
	}
	after, err := generate.Describe(*doc)
	if err != nil {
		return SDKReport{}, err
	}
	before := generate.Contract{}
	if slices.Contains(m.Extras, "sdk") {
		before, err = generate.Describe(m.Document)
		if err != nil {
			return SDKReport{}, err
		}
	}
	cfg.Extras = append(slices.Clone(cfg.Extras), "sdk")
	preview, err := Prepare(cfg, doc)
	if err != nil {
		return SDKReport{}, err
	}
	result := SDKReport{Revision: after.Revision, Changes: generate.Compare(before, after), Targets: []string{"typescript"}, Blocked: preview.Blocked}
	for _, x := range preview.Extras {
		if strings.HasPrefix(x, "sdk-") {
			result.Targets = append(result.Targets, strings.TrimPrefix(x, "sdk-"))
		}
	}
	for _, list := range [][]string{preview.Create, preview.Update, preview.Remove} {
		for _, path := range list {
			if strings.HasPrefix(path, "sdk/") {
				result.Drift = append(result.Drift, path)
			}
		}
	}
	result.Current = before.Revision == after.Revision && len(result.Drift)+len(result.Blocked) == 0
	return result, nil
}

func InspectSDK(d *bp.Document, model string) (generate.Contract, error) {
	c, err := generate.Describe(*d)
	if err != nil {
		return c, err
	}
	if model != "" {
		m, ok := c.Models[model]
		if !ok {
			return generate.Contract{}, errors.New("unknown or private model")
		}
		c.Models = map[string]generate.PublicModel{model: m}
	}
	return c, nil
}
