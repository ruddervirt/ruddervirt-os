// SPDX-License-Identifier: GPL-3.0-only

package components

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Kubectl runs kubectl with args and returns its combined output. The
// caller decides how it runs (with sudo in the TUI, a fake in tests). This
// package imports nothing from ruddervirt-setup, so internal/k3s and
// internal/status can both use it.
type Kubectl func(args ...string) ([]byte, error)

// HelmChartState is what ruddervirt-setup reads from a live component
// HelmChart before it changes it.
type HelmChartState struct {
	// Exists is false when the HelmChart is not on the cluster.
	Exists          bool
	Version         string
	Chart           string
	Repo            string
	FailurePolicy   string
	HasChartContent bool
	// ValuesContent is read only to report a difference. ruddervirt-setup
	// never writes it back on an existing HelmChart.
	ValuesContent string
}

// isNotFound reports whether kubectl output says that the object does not
// exist.
func isNotFound(out []byte) bool {
	s := string(out)
	return strings.Contains(s, "NotFound") || strings.Contains(s, "not found")
}

// LoadHelmChart reads the HelmChart of c. A missing HelmChart is not an
// error: Exists is then false.
func LoadHelmChart(kubectl Kubectl, c Component) (HelmChartState, error) {
	out, err := kubectl("-n", HelmChartNamespace(), "get", "helmchart.helm.cattle.io", c.HelmChart, "-o", "json")
	if err != nil {
		if isNotFound(out) {
			return HelmChartState{}, nil
		}
		return HelmChartState{}, fmt.Errorf("read HelmChart %s/%s: %w: %s", HelmChartNamespace(), c.HelmChart, err, strings.TrimSpace(string(out)))
	}
	var obj struct {
		Spec struct {
			Version       string `json:"version"`
			Chart         string `json:"chart"`
			Repo          string `json:"repo"`
			FailurePolicy string `json:"failurePolicy"`
			ChartContent  string `json:"chartContent"`
			ValuesContent string `json:"valuesContent"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &obj); err != nil {
		return HelmChartState{}, fmt.Errorf("parse HelmChart %s: %w", c.HelmChart, err)
	}
	return HelmChartState{
		Exists:          true,
		Version:         obj.Spec.Version,
		Chart:           obj.Spec.Chart,
		Repo:            obj.Spec.Repo,
		FailurePolicy:   obj.Spec.FailurePolicy,
		HasChartContent: obj.Spec.ChartContent != "",
		ValuesContent:   obj.Spec.ValuesContent,
	}, nil
}

// jobList is the part of `kubectl get jobs -o json` that the job checks use.
type jobList struct {
	Items []jobObject `json:"items"`
}

type jobObject struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Template struct {
			Spec struct {
				Containers []struct {
					Env []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"env"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		Active     int `json:"active"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

// ActiveInstallJobs returns the names of the helm-install-* Jobs in the
// HelmChart namespace that are running now. This covers stabilizer, Aileron,
// and every component, like the guard of stabilizer.
func ActiveInstallJobs(kubectl Kubectl) ([]string, error) {
	out, err := kubectl("-n", HelmChartNamespace(), "get", "jobs", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("list jobs in %s: %w: %s", HelmChartNamespace(), err, strings.TrimSpace(string(out)))
	}
	var list jobList
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("parse jobs in %s: %w", HelmChartNamespace(), err)
	}
	var active []string
	for _, j := range list.Items {
		if strings.HasPrefix(j.Metadata.Name, "helm-install-") && j.Status.Active > 0 {
			active = append(active, j.Metadata.Name)
		}
	}
	return active, nil
}

// ReleasedVersion returns the VERSION of the install Job of c once that Job
// is Complete, like released_version in stabilizer. It returns "" when the
// Job is missing, still running, or failed.
func ReleasedVersion(kubectl Kubectl, c Component) (string, error) {
	out, err := kubectl("-n", HelmChartNamespace(), "get", "job", c.JobName(), "-o", "json")
	if err != nil {
		if isNotFound(out) {
			return "", nil
		}
		return "", fmt.Errorf("read job %s: %w: %s", c.JobName(), err, strings.TrimSpace(string(out)))
	}
	var j jobObject
	if err := json.Unmarshal(out, &j); err != nil {
		return "", fmt.Errorf("parse job %s: %w", c.JobName(), err)
	}
	complete := false
	for _, cond := range j.Status.Conditions {
		if cond.Type == "Complete" && cond.Status == "True" {
			complete = true
		}
	}
	if !complete {
		return "", nil
	}
	for _, ctr := range j.Spec.Template.Spec.Containers {
		for _, e := range ctr.Env {
			if e.Name == "VERSION" {
				return e.Value, nil
			}
		}
	}
	return "", nil
}

// PatchInput is what PlanVersionPatch checks.
type PatchInput struct {
	Component Component
	State     HelmChartState
	Target    string
	// ActiveJobs are the helm-install-* Jobs that run now
	// (ActiveInstallJobs).
	ActiveJobs []string
	// CRDsReleased is the released version of the CRD chart that carries
	// the CRDs of Component (Component.CRDsFrom), and CRDsChartExists says
	// whether that HelmChart exists. Both are ignored when CRDsFrom is
	// empty.
	CRDsReleased    string
	CRDsChartExists bool
}

// PlanVersionPatch applies the guards of stabilizer to a menu change of an
// existing component HelmChart, and returns the merge patch to send. The
// patch has spec.version and nothing else. The guards are:
//
//   - the HelmChart exists, has the listed chart and repo, and has no
//     spec.chartContent;
//   - the target is a listed version;
//   - no downgrade, no major change, and at most max_minor_step minor
//     versions (CheckTransition);
//   - for kube-ovn, kube-ovn-crds has released the target or newer;
//   - failurePolicy is abort;
//   - no helm-install-* Job is active.
func PlanVersionPatch(in PatchInput) ([]byte, error) {
	c, s := in.Component, in.State
	if !s.Exists {
		return nil, fmt.Errorf("%s has no HelmChart, so there is nothing to patch", c.Key)
	}
	if s.HasChartContent {
		return nil, fmt.Errorf("the %s HelmChart uses a local chart (spec.chartContent). ruddervirt-setup cannot change its version", c.Key)
	}
	if s.Chart != c.Chart || s.Repo != c.Repo {
		return nil, fmt.Errorf("the %s HelmChart has chart %q repo %q, not chart %q repo %q. ruddervirt-setup does not change it",
			c.Key, s.Chart, s.Repo, c.Chart, c.Repo)
	}
	if s.Version == in.Target {
		return nil, fmt.Errorf("%s is already at %s", c.Key, in.Target)
	}
	if err := c.CheckTransition(s.Version, in.Target); err != nil {
		return nil, err
	}
	if c.CRDsFrom != "" {
		if !in.CRDsChartExists {
			return nil, fmt.Errorf("%s waits: %s has no HelmChart, so the CRDs of %s cannot be upgraded first", c.Key, c.CRDsFrom, in.Target)
		}
		if !AtLeastRelease(in.CRDsReleased, in.Target) {
			released := in.CRDsReleased
			if released == "" {
				released = "nothing yet"
			}
			return nil, fmt.Errorf("%s waits: %s released %s, and %s needs its CRDs at that release or newer", c.Key, c.CRDsFrom, released, in.Target)
		}
	}
	if s.FailurePolicy != "abort" {
		policy := s.FailurePolicy
		if policy == "" {
			policy = "unset, which means reinstall"
		}
		return nil, fmt.Errorf("the %s HelmChart has failurePolicy %s, not abort. A failed upgrade then runs helm uninstall, so ruddervirt-setup does not upgrade it. Stabilizer claims it, or set failurePolicy: abort on the box",
			c.Key, policy)
	}
	if len(in.ActiveJobs) > 0 {
		return nil, fmt.Errorf("an install job is running (%s). Wait until it finishes, then try again", strings.Join(in.ActiveJobs, ", "))
	}
	return json.Marshal(map[string]any{"spec": map[string]any{"version": in.Target}})
}
