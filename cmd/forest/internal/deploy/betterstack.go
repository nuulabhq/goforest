package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	dnsLabel      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	imagePathPart = regexp.MustCompile(`^[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*$`)
	imageDigest   = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

func dnsName(s string) bool {
	if len(s) > 253 {
		return false
	}
	for label := range strings.SplitSeq(s, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func validateCloudTarget(t Target) error {
	if !dnsName(t.Service) || !dnsLabel.MatchString(t.Namespace) || !dnsLabel.MatchString(t.Container) {
		return errors.New("betterstack requires a Kubernetes deployment name, namespace and container name")
	}
	return nil
}

// ValidateImageRepository accepts an explicit registry and repository without a tag or digest.
func ValidateImageRepository(name string) error {
	invalid := errors.New("use a fully qualified image repository such as ghcr.io/team/app")
	registry, path, ok := strings.Cut(name, "/")
	host, port, hasPort := strings.Cut(registry, ":")
	if !ok || len(name) > 255 || !strings.Contains(host, ".") || !dnsName(host) {
		return invalid
	}
	if hasPort {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return invalid
		}
	}
	for part := range strings.SplitSeq(path, "/") {
		if !imagePathPart.MatchString(part) {
			return invalid
		}
	}
	return nil
}

func validateCloud(t Target, revision string) error {
	if err := validateCloudTarget(t); err != nil {
		return err
	}
	name, digest, _ := strings.Cut(revision, "@")
	if !imageDigest.MatchString(digest) {
		return errors.New("betterstack requires an immutable image reference ending in @sha256: followed by 64 lowercase hex digits")
	}
	return ValidateImageRepository(name)
}

func cloudTools() (binary, config string, err error) {
	config = os.Getenv("BETTERSTACK_KUBECONFIG")
	if !filepath.IsAbs(config) {
		return "", "", errors.New("set BETTERSTACK_KUBECONFIG to the absolute path of a trusted Better Stack cluster kubeconfig")
	}
	if info, err := os.Stat(config); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", "", errors.New("BETTERSTACK_KUBECONFIG must point to a non-empty regular file")
	}
	binary, err = exec.LookPath("kubectl")
	if err != nil || !filepath.IsAbs(binary) {
		return "", "", errors.New("install kubectl on PATH to deploy to Better Stack")
	}
	return binary, config, nil
}

func cloudCredentials() error {
	_, _, err := cloudTools()
	return err
}

// CheckCloudWorkspace keeps the kubectl binary and its trusted configuration
// (which may itself contain executable instructions) outside the MCP workspace.
func CheckCloudWorkspace(root string) error {
	binary, config, err := cloudTools()
	if err != nil {
		return err
	}
	workspace, err := filepath.Abs(root)
	if err != nil {
		return errors.New("cannot locate the MCP workspace")
	}
	resolvedRoot, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return errors.New("cannot resolve the MCP workspace")
	}
	for _, path := range []string{binary, config} {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return errors.New("cannot resolve kubectl or BETTERSTACK_KUBECONFIG")
		}
		for _, candidate := range []string{path, resolved} {
			for _, base := range []string{workspace, resolvedRoot} {
				if rel, err := filepath.Rel(base, candidate); err == nil && filepath.IsLocal(rel) {
					return errors.New("keep kubectl and BETTERSTACK_KUBECONFIG outside the MCP workspace")
				}
			}
		}
	}
	return nil
}

// Decode only rollout fields. Deployment JSON may also contain sensitive app configuration.
type cloudDeployment struct {
	APIVersion, Kind string
	Metadata         struct {
		Name, Namespace, ResourceVersion, DeletionTimestamp string
		Generation                                          int64
	}
	Spec struct {
		Paused   bool
		Replicas int
		Template struct {
			Spec struct {
				Containers []struct{ Name, Image string }
			}
		}
	}
	Status struct {
		ObservedGeneration  int64
		Replicas            int
		UpdatedReplicas     int
		AvailableReplicas   int
		ReadyReplicas       int
		UnavailableReplicas int
		Conditions          []struct{ Type, Status, Reason string }
	}
}

func kubectl(ctx context.Context, t Target, args ...string) (*cloudDeployment, error) {
	binary, config, err := cloudTools()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	args = append(args, "--kubeconfig", config, "--namespace", t.Namespace, "--request-timeout=20s", "-o", "json")
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = filepath.Dir(config)
	cmd.Env = []string{"KUBECTL_KUBERC=false", "HOME=" + os.Getenv("HOME")}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.New("cannot read kubectl output")
	}
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("cannot start kubectl")
	}
	const maxSize = 4 << 20
	data, readErr := io.ReadAll(io.LimitReader(out, maxSize+1))
	out.Close()
	err = cmd.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || readErr != nil || len(data) > maxSize {
		return nil, fmt.Errorf("kubectl %s failed, check cluster access, deployment and permissions", args[0])
	}
	var d cloudDeployment
	if json.Unmarshal(data, &d) != nil || d.APIVersion != "apps/v1" || d.Kind != "Deployment" ||
		d.Metadata.Name != t.Service || d.Metadata.Namespace != t.Namespace ||
		d.Metadata.ResourceVersion == "" || d.Metadata.Generation < 1 {
		return nil, errors.New("kubectl returned an invalid or unexpected Deployment")
	}
	if d.Metadata.DeletionTimestamp != "" || d.Spec.Paused || d.Spec.Replicas < 1 {
		return nil, errors.New("Better Stack deployment must be active with at least one replica")
	}
	return &d, nil
}

func (d *cloudDeployment) container(name string) (int, string, error) {
	index, image := -1, ""
	for i, c := range d.Spec.Template.Spec.Containers {
		if c.Name == name {
			if index != -1 {
				return -1, "", errors.New("ambiguous deployment container")
			}
			index, image = i, c.Image
		}
	}
	if image == "" {
		return -1, "", errors.New("deployment does not contain the requested application container")
	}
	return index, image, nil
}

func submitCloud(ctx context.Context, t Target, revision string) (Result, error) {
	if err := validateCloud(t, revision); err != nil {
		return Result{}, err
	}
	resource := "deployment.apps/" + t.Service
	d, err := kubectl(ctx, t, "get", resource)
	if err != nil {
		return Result{}, err
	}
	index, current, err := d.container(t.Container)
	if err != nil {
		return Result{}, err
	}
	if current != revision {
		// Guard the array index against concurrent edits, then replace just the image.
		patch, _ := json.Marshal([]map[string]string{
			{"op": "test", "path": "/metadata/resourceVersion", "value": d.Metadata.ResourceVersion},
			{"op": "replace", "path": fmt.Sprintf("/spec/template/spec/containers/%d/image", index), "value": revision},
		})
		before := d.Metadata.Generation
		d, err = kubectl(ctx, t, "patch", resource, "--type=json", "--patch", string(patch))
		if err != nil {
			return Result{}, err
		}
		if d.Metadata.Generation <= before {
			return Result{}, errors.New("Kubernetes did not confirm a new deployment generation")
		}
	}
	return d.rollout(t, revision)
}

func statusCloud(ctx context.Context, t Target, id string) (Result, error) {
	if err := validateCloud(t, id); err != nil {
		return Result{}, err
	}
	d, err := kubectl(ctx, t, "get", "deployment.apps/"+t.Service)
	if err != nil {
		return Result{}, err
	}
	return d.rollout(t, id)
}

func (d *cloudDeployment) rollout(t Target, revision string) (Result, error) {
	_, image, err := d.container(t.Container)
	if err != nil {
		return Result{}, err
	}
	r := Result{Provider: t.Provider, ID: revision, Revision: revision, State: "pending"}
	s, desired := d.Status, d.Spec.Replicas
	if image != revision {
		r.State = "failed" // Replaced by a different rollout or changed by admission.
		return r, nil
	}
	if s.ObservedGeneration != d.Metadata.Generation {
		return r, nil // Ignore replica counts and failures from the previous generation.
	}
	available := true
	for _, c := range s.Conditions {
		if c.Type == "Available" && c.Status != "True" {
			available = false
		}
		if (c.Type == "Progressing" && (c.Status == "False" || c.Reason == "ProgressDeadlineExceeded")) ||
			(c.Type == "ReplicaFailure" && c.Status == "True") {
			r.State = "failed"
			return r, nil
		}
	}
	if available && s.Replicas == desired && s.UpdatedReplicas == desired && s.ReadyReplicas == desired &&
		s.AvailableReplicas == desired && s.UnavailableReplicas == 0 {
		r.State = "live"
	}
	return r, nil
}
