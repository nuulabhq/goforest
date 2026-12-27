package security

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

const (
	maxDependencies = 4096
	osvBatchSize    = 100
	osvMaxResponse  = 1 << 20
)

var advisoryID = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[A-Za-z0-9][A-Za-z0-9._-]*$`)

type osvQuery struct {
	Package struct {
		Ecosystem string `json:"ecosystem"`
		Name      string `json:"name"`
	} `json:"package"`
	Version string `json:"version"`
}

func validNPMDependency(name, version string) bool {
	return len(name) <= 214 && npmName.MatchString(name) && len(version) <= 128 &&
		semver.IsValid("v"+version) && strings.Count(version, ".") >= 2
}

// CheckAdvisories explicitly sends dependency names, ecosystems and exact
// versions to OSV. Scan and ScanDir never call it. Matches block the report.
// An incomplete lookup both blocks the report and returns an error.
func (r *Report) CheckAdvisories(ctx context.Context) error {
	return r.checkAdvisories(ctx, http.DefaultTransport)
}

func (r *Report) checkAdvisories(ctx context.Context, transport http.RoundTripper) (err error) {
	r.AdvisoriesChecked = 0
	defer func() {
		if err != nil {
			r.add(Finding{Severity: Block, Code: "dependency.incomplete", Message: "OSV could not verify every dependency. Retry before trusting this package."})
		}
	}()
	if len(r.Dependencies) > maxDependencies {
		return errors.New("too many dependencies for OSV")
	}
	queries := make([]osvQuery, len(r.Dependencies))
	for i, dep := range r.Dependencies {
		// Reports can be constructed by callers, so validate before sending.
		validGo := dep.Ecosystem == "Go" && len(dep.Name) <= 512 && len(dep.Version) <= 128 &&
			module.Check(dep.Name, dep.Version) == nil && strings.Count(dep.Version, ".") >= 2
		validNPM := dep.Ecosystem == "npm" && validNPMDependency(dep.Name, dep.Version)
		if (!validGo && !validNPM) || credential.MatchString(dep.Name) || credential.MatchString(dep.Version) {
			return errors.New("OSV requires an exact Go or npm dependency")
		}
		queries[i].Package.Ecosystem = dep.Ecosystem
		queries[i].Package.Name = dep.Name
		queries[i].Version = strings.TrimPrefix(dep.Version, "v")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	for batch := range slices.Chunk(queries, osvBatchSize) {
		ids, err := queryOSV(ctx, client, batch)
		if err != nil {
			return err
		}
		for _, matches := range ids {
			dep := r.Dependencies[r.AdvisoriesChecked]
			for _, id := range matches {
				r.add(Finding{
					Severity: Block, Code: "dependency.advisory", File: dep.File,
					Message: fmt.Sprintf("OSV reports %s for %s@%s.", id, dep.Name, dep.Version),
				})
			}
			r.AdvisoriesChecked++
		}
	}
	return nil
}

// https://google.github.io/osv.dev/post-v1-querybatch/ guarantees that
// results match request order. An empty object means no known advisories.
func queryOSV(ctx context.Context, client *http.Client, batch []osvQuery) ([][]string, error) {
	payload, err := json.Marshal(map[string][]osvQuery{"queries": batch})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.osv.dev/v1/querybatch", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("OSV request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OSV returned HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, osvMaxResponse+1))
	if err != nil || len(body) > osvMaxResponse {
		return nil, errors.New("unreadable or oversized OSV response")
	}
	var response struct {
		Results []map[string]json.RawMessage `json:"results"`
	}
	invalid := errors.New("invalid or incomplete OSV response")
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if !json.Valid(body) || dec.Decode(&response) != nil || len(response.Results) != len(batch) {
		return nil, invalid
	}
	ids := make([][]string, len(batch))
	for i, result := range response.Results {
		if result != nil && len(result) == 0 {
			continue
		}
		// Reject pagination, null results, error objects, or schema changes.
		var matches []struct{ ID string }
		if len(result) != 1 || json.Unmarshal(result["vulns"], &matches) != nil || matches == nil {
			return nil, invalid
		}
		for _, match := range matches {
			if len(match.ID) > 128 || !advisoryID.MatchString(match.ID) {
				return nil, invalid
			}
			ids[i] = append(ids[i], match.ID)
		}
	}
	return ids, nil
}
