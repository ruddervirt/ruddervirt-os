// SPDX-License-Identifier: GPL-3.0-only

package k3s

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"ruddervirt-setup/internal/components"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/manifests"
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

// installJobWait is the number of tries and the interval of
// waitForNoActiveInstallJobs. It is a variable so that tests do not sleep.
var installJobWait = struct {
	attempts int
	interval time.Duration
}{120, 5 * time.Second}

// waitForNoActiveInstallJobs waits until no helm-install-* Job in the
// HelmChart namespace is active. A step that applied another HelmChart just
// before (a storage engine, for example) can still have its install Job
// running. The guards of PlanVersionPatch refuse a patch while any Job is
// active, so wait for it here and do not fail at once. On a timeout it
// returns nil: the caller reads the Jobs again, and the guard then explains
// the refusal.
func waitForNoActiveInstallJobs(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg) {
	active, err := components.ActiveInstallJobs(componentKubectl)
	if err != nil || len(active) == 0 {
		return
	}
	_ = PollUntil(ch, wrap, fmt.Sprintf("Waiting for the running install jobs (%s) to finish", strings.Join(active, ", ")),
		installJobWait.attempts, installJobWait.interval, func() bool {
			active, err := components.ActiveInstallJobs(componentKubectl)
			return err == nil && len(active) == 0
		})
}

// waitForRelease waits until the install Job of c completed for version.
// After a patch, helm-controller replaces the Job, so a wait on the Job name
// alone can see the old Job that already completed. It stops early when the
// Job is stuck (components.InstallStuckAfter): the release failed under
// failurePolicy abort, and no wait ends that.
func waitForRelease(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, c components.Component, version string) error {
	stuck := false
	err := PollUntil(ch, wrap, fmt.Sprintf("Waiting for %s to release %s", c.Key, version), releaseWait.attempts, releaseWait.interval, func() bool {
		released, err := components.ReleasedVersion(componentKubectl, c)
		if err == nil && released == version {
			return true
		}
		stuck, _ = components.InstallJobStuck(componentKubectl, c.JobName())
		return stuck
	})
	if stuck {
		return c.FailedReleaseError()
	}
	return err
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
//   - No HelmChart: call create, which creates the full manifest with
//     kubectl create (manifests.RenderAndCreate). create is nil when the
//     caller must not create it; that is an error. If create returns
//     manifests.ErrAlreadyExists, stabilizer created the HelmChart in
//     between, and it is handled as an existing one.
//   - A HelmChart at desired, or at a newer version: change nothing. The
//     live version is the truth, and nothing here downgrades.
//   - A HelmChart at an older version: wait for running install jobs, read
//     the HelmChart again, and decide again on that fresh read. Then send a
//     patch of spec.version only, after the guards of
//     components.PlanVersionPatch, and wait for the release. The patch tests
//     the version it read, so a change by stabilizer in between makes the API
//     server refuse it.
//   - A HelmChart at an older version whose failurePolicy is not abort: show
//     a warning and change nothing. ruddervirt-setup does not upgrade such a
//     HelmChart. A multus HelmChart from an older ruddervirt-setup has no
//     failurePolicy, and the install steps must not fail on it each time.
//   - A HelmChart whose own install job is stuck (its release failed under
//     abort): return an error that says how to clear it. A stuck job of
//     another chart only gives a warning.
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
		if err := create(target); !errors.Is(err, manifests.ErrAlreadyExists) {
			return componentCreated, err
		}
		ch <- wrap(fmt.Sprintf("The %s HelmChart was created by someone else (stabilizer adoption) in the meantime. Using it.", c.Key))
		if state, err = components.LoadHelmChart(componentKubectl, c); err != nil {
			return componentUnchanged, err
		}
		if !state.Exists {
			return componentUnchanged, fmt.Errorf("kubectl create of the %s HelmChart said it already exists, but it cannot be read", c.Key)
		}
	}

	// Decide once before the wait, so that a HelmChart with nothing to change
	// does not wait for install jobs at all.
	if _, done, err := componentUpgradeTarget(ch, wrap, c, state, desired); err != nil || done {
		return componentUnchanged, err
	}

	// The wait can take minutes, and the job it waits for can be a
	// stabilizer upgrade of this same component. Read the HelmChart again and
	// decide on that read.
	waitForNoActiveInstallJobs(ch, wrap)
	if state, err = components.LoadHelmChart(componentKubectl, c); err != nil {
		return componentUnchanged, err
	}
	if !state.Exists {
		return componentUnchanged, fmt.Errorf("the %s HelmChart was deleted while ruddervirt-setup waited", c.Key)
	}
	target, done, err := componentUpgradeTarget(ch, wrap, c, state, desired)
	if err != nil || done {
		return componentUnchanged, err
	}

	jobs, err := components.ListInstallJobs(componentKubectl)
	if err != nil {
		return componentUnchanged, err
	}
	if jobs.IsStuck(c) {
		return componentUnchanged, c.FailedReleaseError()
	}
	if len(jobs.Stuck) > 0 {
		ch <- wrap(fmt.Sprintf("WARNING: these install jobs wait for operator intervention after a failed release: %s. They do not block %s.", strings.Join(jobs.Stuck, ", "), c.Key))
	}
	in := components.PatchInput{Component: c, State: state, Target: target, ActiveJobs: jobs.Running}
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
	patch, err := components.PlanVersionPatch(in)
	if err != nil {
		return componentUnchanged, err
	}
	live := state.Version
	ch <- wrap(fmt.Sprintf("Patching %s/%s spec.version %s -> %s...", components.HelmChartNamespace(), c.HelmChart, live, target))
	if patchErr := exec.RunStreamed(ch, wrap, kubectlBinPath, "-n", components.HelmChartNamespace(), "patch", "helmchart.helm.cattle.io", c.HelmChart,
		"--type=json", "-p", string(patch)); patchErr != nil {
		// The test step of the patch fails when the version changed after
		// the read. Read again to tell that case from other errors.
		after, err := components.LoadHelmChart(componentKubectl, c)
		if err != nil || !after.Exists || after.Version == live {
			return componentUnchanged, patchErr
		}
		ch <- wrap(fmt.Sprintf("%s changed from %s to %s in the meantime (stabilizer). The patch was not applied.", c.Key, live, after.Version))
		if cmp, ok := components.CompareVersions(after.Version, target); ok && cmp >= 0 {
			return componentUnchanged, nil
		}
		return componentUnchanged, fmt.Errorf("%s changed from %s to %s while ruddervirt-setup patched it to %s. Apply again", c.Key, live, after.Version, target)
	}
	return componentPatched, waitForRelease(ch, wrap, c, target)
}

// componentUpgradeTarget decides what ensureComponentVersion does with an
// existing HelmChart in state. done is true when nothing changes: the
// HelmChart is at desired or newer, or its failurePolicy is not abort (a
// warning). Otherwise target is the listed version to patch to.
func componentUpgradeTarget(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, c components.Component, state components.HelmChartState, desired string) (target string, done bool, err error) {
	live := state.Version
	if desired == live {
		ch <- wrap(fmt.Sprintf("%s is at %s. Nothing to change.", c.Key, live))
		return "", true, nil
	}
	if cmp, ok := components.CompareVersions(desired, live); ok && cmp < 0 {
		ch <- wrap(fmt.Sprintf("%s runs %s on the cluster, which is newer than %s. Keeping %s.", c.Key, live, desired, live))
		return "", true, nil
	}
	target, ok := c.Canonical(desired)
	if !ok {
		return "", false, fmt.Errorf("%s %q is not a listed version; listed: %v", c.Key, desired, c.VersionStrings())
	}
	if target == live {
		ch <- wrap(fmt.Sprintf("%s is at %s. Nothing to change.", c.Key, live))
		return "", true, nil
	}
	if state.FailurePolicy != "abort" {
		policy := state.FailurePolicy
		if policy == "" {
			policy = "unset"
		}
		ch <- wrap(fmt.Sprintf("WARNING: the %s HelmChart has failurePolicy %s, not abort. A failed upgrade then runs helm uninstall, so ruddervirt-setup does not upgrade it. %s stays at %s, not %s. Set failurePolicy: abort on the box, or let stabilizer claim it.",
			c.Key, policy, c.Key, live, target))
		return "", true, nil
	}
	return target, false, nil
}

// operatorInstalledWithoutChart reports whether c (kubevirt or cdi) runs
// from a kubectl apply of an older ruddervirt-setup: its operator Deployment
// exists, but it has no HelmChart. ruddervirt-setup then leaves it alone,
// and stabilizer adopts it.
//
// Only a NotFound answer means "no operator". Any other kubectl error (a
// timeout, an API or sudo error) is returned. Otherwise a kubectl-applied
// install looks like a fresh cluster, and the full HelmChart goes over it.
func operatorInstalledWithoutChart(c components.Component) (bool, error) {
	if c.Adopt == nil || c.Adopt.OperatorDeployment == "" {
		return false, nil
	}
	out, err := componentKubectl("-n", c.Adopt.TargetNamespace, "get", "deployment", c.Adopt.OperatorDeployment)
	if err == nil {
		return true, nil
	}
	if isNotFoundOutput(out) {
		return false, nil
	}
	return false, fmt.Errorf("read deployment %s/%s: %w: %s", c.Adopt.TargetNamespace, c.Adopt.OperatorDeployment, err, strings.TrimSpace(string(out)))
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

// objectGeneration returns metadata.generation of the object resource/name
// in the HelmChart namespace. exists is false when the object does not
// exist.
func objectGeneration(resource, name string) (gen int64, exists bool, err error) {
	out, err := componentKubectl("-n", components.HelmChartNamespace(), "get", resource, name, "-o", "json")
	if err != nil {
		if isNotFoundOutput(out) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("read %s %s: %w: %s", resource, name, err, strings.TrimSpace(string(out)))
	}
	var obj struct {
		Metadata struct {
			Generation int64 `json:"generation"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(out, &obj); err != nil {
		return 0, false, fmt.Errorf("parse %s %s: %w", resource, name, err)
	}
	return obj.Metadata.Generation, true, nil
}

// applyAndWaitForJob runs apply, which applies the object resource/name (a
// HelmChart or a HelmChartConfig), and then waits for the install Job
// jobName that the change starts.
//
//   - The apply created the object or changed its spec (metadata.generation
//     changed): helm-controller replaces the Job, so wait until a Job with a
//     new UID is Complete. A wait on the Job name alone can see the old Job
//     that already completed.
//   - The apply changed nothing: helm-controller starts no new Job. Call
//     unchanged (nil means do not wait), because a wait for a new Job never
//     ends.
func applyAndWaitForJob(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, resource, name, jobName string, apply, unchanged func() error) error {
	before, existed, err := objectGeneration(resource, name)
	if err != nil {
		return err
	}
	oldUID, err := jobUID(jobName)
	if err != nil {
		return err
	}
	if err := apply(); err != nil {
		return err
	}
	after, _, err := objectGeneration(resource, name)
	if err != nil {
		return err
	}
	if existed && after == before {
		ch <- wrap(fmt.Sprintf("%s %s did not change.", resource, name))
		if unchanged == nil {
			return nil
		}
		return unchanged()
	}
	return waitForJobReplaced(ch, wrap, jobName, oldUID)
}

// waitForJobReplaced waits until helm-controller replaced the install Job
// name (its UID is not oldUID) and the new Job is Complete. A change of a
// HelmChartConfig keeps the chart version, so waitForRelease cannot see it.
//
// It stops early when the new Job is stuck (components.InstallStuckAfter):
// the release failed under failurePolicy abort, and no wait ends that.
func waitForJobReplaced(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, name, oldUID string) error {
	stuck := false
	err := PollUntil(ch, wrap, fmt.Sprintf("Waiting for a new %s job to complete", name), releaseWait.attempts, releaseWait.interval, func() bool {
		j, ok := getInstallJob(name)
		if !ok || j.Metadata.UID == "" || j.Metadata.UID == oldUID {
			return false
		}
		for _, c := range j.Status.Conditions {
			if c.Type == "Complete" && c.Status == "True" {
				return true
			}
		}
		stuck, _ = components.InstallJobStuck(componentKubectl, name)
		return stuck
	})
	if stuck {
		return fmt.Errorf("%s", components.FailedReleaseMessage(strings.TrimPrefix(name, "helm-install-"), components.HelmChartNamespace()))
	}
	return err
}
