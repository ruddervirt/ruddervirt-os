// SPDX-License-Identifier: GPL-3.0-only

package k3s

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"ruddervirt-setup/internal/components"
	"ruddervirt-setup/internal/exec"
)

// This file makes the install steps and the Update screen coexist with
// stabilizer, which changes the same component HelmCharts (kube-ovn-crds,
// kube-ovn, multus, kubevirt, cdi). See the package comment of
// internal/components for the rules.

// componentKubectl runs kubectl with sudo and returns the combined output.
// It is a variable so that tests can replace it.
var componentKubectl components.Kubectl = func(args ...string) ([]byte, error) {
	return exec.RunPrivileged(kubectlBinPath, args...).CombinedOutput()
}

// kubectlBinPath is the kubectl wrapper that every step uses.
const kubectlBinPath = "/usr/local/bin/kubectl"

// releaseWait is the number of tries and the interval of waitForRelease. It
// is a variable so that tests do not sleep.
var releaseWait = struct {
	attempts int
	interval time.Duration
}{180, 5 * time.Second}

// waitForRelease waits until the install Job of c completed for version.
// After a patch, helm-controller replaces the Job, so a wait on the Job name
// alone can see the old Job that already completed.
func waitForRelease(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, c components.Component, version string) error {
	return PollUntil(ch, wrap, fmt.Sprintf("Waiting for %s to release %s", c.Key, version), releaseWait.attempts, releaseWait.interval, func() bool {
		released, err := components.ReleasedVersion(componentKubectl, c)
		return err == nil && released == version
	})
}

// componentResult says what ensureComponentVersion did.
type componentResult int

const (
	componentUnchanged componentResult = iota
	componentCreated
	componentPatched
)

// ensureComponentVersion makes the HelmChart of c run desired.
//
//   - No HelmChart: call create, which applies the full manifest. create is
//     nil when the caller must not create it; that is an error.
//   - A HelmChart at desired, or at a newer version: change nothing. The
//     live version is the truth, and nothing here downgrades.
//   - A HelmChart at an older version: send a merge patch of spec.version
//     only, after the guards of components.PlanVersionPatch, then wait for
//     the release.
//
// It never applies the manifest over an existing HelmChart, so valuesContent
// and every other field that stabilizer or an operator set stay.
func ensureComponentVersion(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, c components.Component, desired string, create func(version string) error) (componentResult, error) {
	state, err := components.LoadHelmChart(componentKubectl, c)
	if err != nil {
		return componentUnchanged, err
	}
	if !state.Exists {
		if create == nil {
			return componentUnchanged, fmt.Errorf("%s has no HelmChart", c.Key)
		}
		target, ok := c.Canonical(desired)
		if !ok {
			return componentUnchanged, fmt.Errorf("%s %q is not a listed version; listed: %v", c.Key, desired, c.VersionStrings())
		}
		return componentCreated, create(target)
	}

	live := state.Version
	if desired == live {
		ch <- wrap(fmt.Sprintf("%s is at %s. Nothing to change.", c.Key, live))
		return componentUnchanged, nil
	}
	if cmp, ok := components.CompareVersions(desired, live); ok && cmp < 0 {
		ch <- wrap(fmt.Sprintf("%s runs %s on the cluster, which is newer than %s. Keeping %s.", c.Key, live, desired, live))
		return componentUnchanged, nil
	}
	target, ok := c.Canonical(desired)
	if !ok {
		return componentUnchanged, fmt.Errorf("%s %q is not a listed version; listed: %v", c.Key, desired, c.VersionStrings())
	}
	if target == live {
		ch <- wrap(fmt.Sprintf("%s is at %s. Nothing to change.", c.Key, live))
		return componentUnchanged, nil
	}

	in := components.PatchInput{Component: c, State: state, Target: target}
	if c.CRDsFrom != "" {
		crds := components.MustGet(c.CRDsFrom)
		crdsState, err := components.LoadHelmChart(componentKubectl, crds)
		if err != nil {
			return componentUnchanged, err
		}
		in.CRDsChartExists = crdsState.Exists
		if crdsState.Exists {
			if in.CRDsReleased, err = components.ReleasedVersion(componentKubectl, crds); err != nil {
				return componentUnchanged, err
			}
		}
	}
	if in.ActiveJobs, err = components.ActiveInstallJobs(componentKubectl); err != nil {
		return componentUnchanged, err
	}
	patch, err := components.PlanVersionPatch(in)
	if err != nil {
		return componentUnchanged, err
	}
	ch <- wrap(fmt.Sprintf("Patching %s/%s spec.version %s -> %s...", components.HelmChartNamespace(), c.HelmChart, live, target))
	if err := exec.RunStreamed(ch, wrap, kubectlBinPath, "-n", components.HelmChartNamespace(), "patch", "helmchart.helm.cattle.io", c.HelmChart,
		"--type=merge", "-p", string(patch)); err != nil {
		return componentUnchanged, err
	}
	return componentPatched, waitForRelease(ch, wrap, c, target)
}

// operatorInstalledWithoutChart reports whether c (kubevirt or cdi) runs
// from a kubectl apply of an older ruddervirt-setup: its operator Deployment
// exists, but it has no HelmChart. ruddervirt-setup then leaves it alone,
// and stabilizer adopts it.
func operatorInstalledWithoutChart(c components.Component) bool {
	if c.Adopt == nil || c.Adopt.OperatorDeployment == "" {
		return false
	}
	_, err := componentKubectl("-n", c.Adopt.TargetNamespace, "get", "deployment", c.Adopt.OperatorDeployment)
	return err == nil
}

// helmChartCRDHasForceConflicts reports whether the HelmChart CRD of this
// k3s declares spec.forceConflicts. An older helm-controller has no such
// field, and the API server then drops it in silence. The kube-ovn-crds
// install then fails on a field-manager conflict. Stabilizer checks the same
// schema before it adopts.
func helmChartCRDHasForceConflicts() bool {
	out, err := componentKubectl("get", "crd", "helmcharts.helm.cattle.io", "-o",
		"jsonpath={.spec.versions[*].schema.openAPIV3Schema.properties.spec.properties.forceConflicts.type}")
	return err == nil && strings.TrimSpace(string(out)) != ""
}

// liveMasterNodes returns the masterNodes value of a kube-ovn valuesContent,
// sorted. ok is false when the value cannot be read.
func liveMasterNodes(valuesContent string) ([]string, bool) {
	var v struct {
		MasterNodes []string `yaml:"masterNodes"`
	}
	if err := yaml.Unmarshal([]byte(valuesContent), &v); err != nil || len(v.MasterNodes) == 0 {
		return nil, false
	}
	out := append([]string(nil), v.MasterNodes...)
	sort.Strings(out)
	return out, true
}

// sameNodeSet reports whether a and b hold the same addresses.
func sameNodeSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	as := append([]string(nil), a...)
	bs := append([]string(nil), b...)
	sort.Strings(as)
	sort.Strings(bs)
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

// kubeOvnConfigMasterNodes returns the masterNodes of the HelmChartConfig
// kube-system/kube-ovn (manifests/kube-ovn-config.yaml). ok is false when
// that object does not exist or has no masterNodes.
func kubeOvnConfigMasterNodes() ([]string, bool, error) {
	out, err := componentKubectl("-n", components.HelmChartNamespace(), "get", "helmchartconfig.helm.cattle.io", "kube-ovn", "-o", "json")
	if err != nil {
		if isNotFoundOutput(out) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read HelmChartConfig kube-ovn: %w: %s", err, strings.TrimSpace(string(out)))
	}
	var obj struct {
		Spec struct {
			ValuesContent string `json:"valuesContent"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &obj); err != nil {
		return nil, false, fmt.Errorf("parse HelmChartConfig kube-ovn: %w", err)
	}
	nodes, ok := liveMasterNodes(obj.Spec.ValuesContent)
	return nodes, ok, nil
}

func isNotFoundOutput(out []byte) bool {
	s := string(out)
	return strings.Contains(s, "NotFound") || strings.Contains(s, "not found")
}

// installJob is the part of a Job that waitForJobReplaced reads.
type installJob struct {
	Metadata struct {
		UID string `json:"uid"`
	} `json:"metadata"`
	Status struct {
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

func getInstallJob(name string) (installJob, bool) {
	out, err := componentKubectl("-n", components.HelmChartNamespace(), "get", "job", name, "-o", "json")
	if err != nil {
		return installJob{}, false
	}
	var j installJob
	if json.Unmarshal(out, &j) != nil {
		return installJob{}, false
	}
	return j, true
}

// jobUID returns the UID of the install Job name, or "" when it does not
// exist.
func jobUID(name string) (string, error) {
	out, err := componentKubectl("-n", components.HelmChartNamespace(), "get", "job", name, "-o", "json")
	if err != nil {
		if isNotFoundOutput(out) {
			return "", nil
		}
		return "", fmt.Errorf("read job %s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	var j installJob
	if err := json.Unmarshal(out, &j); err != nil {
		return "", fmt.Errorf("parse job %s: %w", name, err)
	}
	return j.Metadata.UID, nil
}

// waitForJobReplaced waits until helm-controller replaced the install Job
// name (its UID is not oldUID) and the new Job is Complete. A change of a
// HelmChartConfig keeps the chart version, so waitForRelease cannot see it.
func waitForJobReplaced(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, name, oldUID string) error {
	return PollUntil(ch, wrap, fmt.Sprintf("Waiting for a new %s job to complete", name), releaseWait.attempts, releaseWait.interval, func() bool {
		j, ok := getInstallJob(name)
		if !ok || j.Metadata.UID == "" || j.Metadata.UID == oldUID {
			return false
		}
		for _, c := range j.Status.Conditions {
			if c.Type == "Complete" && c.Status == "True" {
				return true
			}
		}
		return false
	})
}
