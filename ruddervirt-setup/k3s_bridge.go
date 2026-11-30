// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"fmt"
	"os"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/components"
	"ruddervirt-setup/internal/config"
	execpkg "ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/k3s"
	"ruddervirt-setup/internal/status"
	versionspkg "ruddervirt-setup/internal/versions"
)

// resolveK3sVersion returns the configured k3s version in cfg, or
// versionspkg.DefaultK3sVersion if it is not set. installK3sStep and
// planK3sInstall both use it, so the two always agree about the desired
// version. It is here and not in internal/k3s, because installK3sStep below
// makes the stepDoneMsg of package main directly. A move makes internal/k3s
// import internal/installsteps only for that message. The resolve*Version
// functions in storage.go and kubevirt_bridge.go are here for the same
// reason.
func resolveK3sVersion(cfg config.Config) string {
	v := strings.TrimSpace(cfg.Versions.K3s)
	if v == "" {
		return versionspkg.DefaultK3sVersion
	}
	return v
}

// planK3sInstall shows a preview of installK3sStep. It compares the resolved
// version string exactly, because in the steady state the configured version
// is exactly the version that is on disk.
func planK3sInstall(cfg config.Config) string {
	version := resolveK3sVersion(cfg)
	if installed, ok := k3s.InstalledK3sVersion(); ok && installed == version {
		return fmt.Sprintf("skip - k3s %s already installed", version)
	}
	return fmt.Sprintf("will download k3s %s", version)
}

// installK3sStep, renderK3sConfigStep, applyKubeOvnStep, and prepareK3sStep
// connect the functions of internal/k3s, which do not use Config, to the
// installsteps.Step{Run, Plan} shape (install_steps.go).
func installK3sStep(cfg config.Config, ch chan<- installsteps.StepMsg) {
	const label = "Installing k3s"
	version := resolveK3sVersion(cfg)
	err := k3s.InstallK3sStep(version, ch, wrapStepOutput)
	ch <- stepDoneMsg{Label: label, Err: err}
}

func renderK3sConfigStep(cfg config.Config, ch chan<- installsteps.StepMsg) {
	const label = "Rendering k3s config"
	err := k3s.RenderK3sConfigStep(cfg.Network, ch, wrapStepOutput, execpkg.ReadFilePrivileged, config.WritePrivileged)
	ch <- stepDoneMsg{Label: label, Err: err}
}

// planRenderK3sConfig shows a preview of renderK3sConfigStep. The one case
// to point out is a configuration from the operator that the step does not
// change, because "Rendering k3s config" otherwise looks like it changes the
// file.
func planRenderK3sConfig(cfg config.Config) string {
	if line, ok := planConfigReadProblem(); ok {
		return line
	}
	if owned, reason := k3s.ConfigIsOperatorOwned(os.ReadFile); owned {
		return fmt.Sprintf("skip - %s; leaving it as-is", reason)
	}
	return fmt.Sprintf("will render %s from %s", k3s.ClusterConfigPath, k3s.ConfigTemplatePath)
}

// planConfigReadProblem changes a k3s configuration that cannot be read or
// parsed into a plan line, for the three previews whose answer depends on
// it. Without this, they show "new cluster" with no message, and the
// pipeline then overwrites a configuration that it could not read. That file
// probably comes from an operator with sudo and has mode 0600. It reads with
// plain os.ReadFile, never with privilege, because Step.Plan must never
// cause a sudo prompt, which conflicts with the raw terminal mode of
// bubbletea (see the doc comment of installsteps.Step).
func planConfigReadProblem() (string, bool) {
	if _, err := k3s.ReadMembership(os.ReadFile, k3s.ClusterConfigPath); err != nil {
		return fmt.Sprintf(
			"cannot read %s (%v) - make it readable (mode 0644) so the installer can tell whether this node joins an existing cluster",
			k3s.ClusterConfigPath, err,
		), true
	}
	return "", false
}

// joiningCluster reports the cluster that this node is configured to join,
// from the configuration that the next k3s start uses (see
// k3s.NodeMembership). It is empty when the node starts its own cluster,
// which is the current single-node default.
func joiningCluster() string {
	return k3s.NodeMembership(execpkg.ReadFilePrivileged).JoinServer
}

// resolveKubeOvnVersion, resolveMultusVersion, and resolveAileronVersion are
// like resolveK3sVersion, for the other cluster-wide components. They are
// separate from applyKubeOvnStep and prepareK3sStep below, so
// clusterUpgradePending can ask "what will this step apply?" and get exactly
// the answer that the step uses. planK3sInstall shares resolveK3sVersion for
// the same reason.
func resolveKubeOvnVersion(cfg config.Config) string {
	if v := strings.TrimSpace(cfg.Versions.KubeOVN); v != "" {
		return v
	}
	return versionspkg.DefaultKubeOVNVersion
}

func resolveMultusVersion(cfg config.Config) string {
	if v := strings.TrimSpace(cfg.Versions.Multus); v != "" {
		return v
	}
	return versionspkg.DefaultMultusVersion
}

func resolveAileronVersion(cfg config.Config) string {
	if v := strings.TrimSpace(cfg.Versions.Aileron); v != "" {
		return v
	}
	return versionspkg.DefaultAileronVersion
}

// desiredClusterVersion returns the version that this node applies for one
// cluster-scoped config.SettingField key.
func desiredClusterVersion(cfg config.Config, key string) string {
	switch key {
	case "versions.kubeovn":
		return resolveKubeOvnVersion(cfg)
	case "versions.multus":
		return resolveMultusVersion(cfg)
	case "versions.kubevirt":
		return resolveKubeVirtVersion(cfg)
	case "versions.cdi":
		return resolveCDIVersion(cfg)
	case "versions.aileron":
		return resolveAileronVersion(cfg)
	}
	return ""
}

// clusterUpgradePending reports whether this node applies a newer version
// than the live cluster runs, for any of keys. It names the first such
// component.
//
// With this function, any control-plane node can do a cluster-wide upgrade,
// and a plain join install still skips the cluster-wide steps. A joining
// node skips those steps because the cluster already has what they apply,
// not because of which node runs them. When the desired version of a
// component is different, the step has real work, and it runs on the node
// where the operator started the upgrade.
//
// It treats unknown values carefully, on purpose. A component that the probe
// could not read (an empty string: the API is not reachable, or k3s is not
// up yet) never counts as pending. On a joining node, each of these
// components is already installed. Thus an empty answer means that the probe
// failed. To apply the CNI or the KubeVirt CR again to a live production
// cluster because of a failed probe is exactly the wrong decision.
//
// Only a clear sign of an upgrade counts. A desired version older than the
// cluster version is an old configuration, never an upgrade. When any
// difference counted, a joining node showed "cluster-wide upgrade" and
// rolled the cluster back (clusterVersionConflict refuses that case before
// this function runs). Versions that do not parse as semver also do not
// count.
func clusterUpgradePending(cfg config.Config, live map[string]string, keys ...string) (string, bool) {
	for _, key := range keys {
		running := live[key]
		if running == "" {
			continue
		}
		desired := desiredClusterVersion(cfg, key)
		// components.CompareVersions reads both the release tags
		// ("v0.0.63") and the chart versions of the stabilizer catalog
		// ("1.9.1+fix.1", "4.3.204").
		if cmp, ok := components.CompareVersions(desired, running); ok && cmp > 0 {
			return fmt.Sprintf("%s %s -> %s", strings.TrimPrefix(key, "versions."), running, desired), true
		}
	}
	return "", false
}

// clusterVersionConflict is the last check before a cluster-wide step writes
// anything. It compares the version that the live cluster runs now (live,
// which the caller probed immediately before) with the version that this
// node is about to apply, and with the version that this session saw when it
// started (cfg.ClusterBaseline). It returns an error that names the
// component when the apply overwrites a change from someone else:
//
//   - running == desired: nothing to do for this component, and never a
//     conflict. This includes a new Apply after an upgrade from this
//     session, and another node that applied the same version.
//   - The session saw a version, and the cluster is no longer at it:
//     another node (or a remote upgrade) changed it during the session.
//     Fail and do not overwrite, in either direction. The operator selected
//     their versions for a cluster state that no longer exists.
//   - The session never got this version (the startup probe failed, for
//     example because there was no cached sudo yet): there is no baseline to
//     compare, so refuse only a downgrade.
//
// Unknown values do not block, like in clusterUpgradePending. An empty live
// value (the probe failed, or the component is not installed yet on a new
// install) does not show a change, so it never fails the step.
//
// The components that stabilizer also upgrades (config.ComponentFieldKeys)
// are not checked here. Their live HelmChart is the truth and the last write
// wins, so a change on the cluster during the session is not a conflict. The
// step reads the live spec.version again and never downgrades it (see
// ensureComponentVersion in internal/k3s).
func clusterVersionConflict(cfg config.Config, live map[string]string, keys ...string) error {
	for _, key := range keys {
		if _, ok := config.ComponentFieldKeys[key]; ok {
			continue
		}
		running := live[key]
		desired := desiredClusterVersion(cfg, key)
		if running == "" || desired == "" || running == desired {
			continue
		}
		name := strings.TrimPrefix(key, "versions.")
		if seen := cfg.ClusterBaseline[key]; seen != "" {
			if seen != running {
				return fmt.Errorf("%s changed on the cluster from %s to %s while this session was open. Another node probably upgraded it. %s %s was not applied. Restart ruddervirt-setup to load the current cluster versions, then try again",
					name, seen, running, name, desired)
			}
			continue
		}
		if cmp, ok := versionspkg.CompareSemver(desired, running); ok && cmp < 0 {
			return fmt.Errorf("%s: the cluster runs %s, which is newer than %s on this node. ruddervirt-setup does not downgrade. Restart ruddervirt-setup to load the current cluster versions, then try again",
				name, running, desired)
		}
	}
	return nil
}

// guardedClusterKeys removes versions.aileron from keys when a "stabilizer"
// HelmChart owns Aileron. PrepareK3sStep then never applies it, so the
// configured Aileron version of this node does not matter and must not fail
// the step.
func guardedClusterKeys(keys []string) []string {
	if !slices.Contains(keys, "versions.aileron") || !stabilizerChartPresent() {
		return keys
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if k != "versions.aileron" {
			out = append(out, k)
		}
	}
	return out
}

// checkClusterVersions probes the live cluster and runs
// clusterVersionConflict for keys. It returns the probe result, so the
// caller (skipWhenJoining) can use it again and does not ask the cluster two
// times.
func checkClusterVersions(cfg config.Config, keys []string) (map[string]string, error) {
	live := clusterComponentVersionsByFieldKey(status.FetchClusterComponentVersions(kubectlBinPath))
	return live, clusterVersionConflict(cfg, live, guardedClusterKeys(keys)...)
}

// skipWhenJoining reports and completes the step label when this node joins
// an existing cluster and the cluster already runs each version that the
// step applies. It then returns true, so the caller returns early.
//
// keys are the cluster-scoped components that the step applies (see
// clusterUpgradePending). An apply with nothing to change is at best not
// necessary, and at worst restarts the CNI or the KubeVirt operator on a
// live cluster for no reason. An apply when a version is really different is
// the upgrade that the operator asked for, and any control-plane node can do
// it.
func skipWhenJoining(label string, keys []string, cfg config.Config, live map[string]string, ch chan<- installsteps.StepMsg) bool {
	server := joiningCluster()
	if server == "" {
		return false
	}
	if pending, ok := clusterUpgradePending(cfg, live, keys...); ok {
		ch <- stepOutputMsg(fmt.Sprintf(
			"Joining the existing cluster at %s, but %s is a cluster-wide upgrade - applying it from this node", server, pending))
		return false
	}
	ch <- stepOutputMsg(fmt.Sprintf(
		"Joining the existing cluster at %s - the cluster already runs what %q applies, skipping", server, label))
	ch <- stepDoneMsg{Label: label}
	return true
}

// planJoinSkip returns the plan line for a cluster-wide step on a joining
// node, and whether there is one. True covers all three join cases: the step
// is skipped, the step runs to apply a cluster-wide upgrade, or the k3s
// configuration cannot be read (nothing about the role of this node can show
// until that is fixed). False means that this node owns its own cluster, so
// the caller shows the usual preview of the step.
//
// It reads with plain os.ReadFile and a non-interactive cluster probe, never
// with a privileged command. It has the same Step.Plan rule as
// planConfigReadProblem.
func planJoinSkip(cfg config.Config, keys ...string) (string, bool) {
	if line, ok := planConfigReadProblem(); ok {
		return line, true
	}
	server := k3s.NodeMembership(os.ReadFile).JoinServer
	if server == "" {
		return "", false
	}
	live := clusterComponentVersionsByFieldKey(status.FetchClusterComponentVersions(kubectlBinPath))
	if pending, ok := clusterUpgradePending(cfg, live, keys...); ok {
		return "will run - cluster-wide upgrade (" + pending + ") applied from this node", true
	}
	return "skip - joining the existing cluster at " + server + ", which already runs these versions", true
}

// planClusterConflict shows a preview of checkClusterVersions in the plan
// line of a cluster-wide step. Thus a version that changed after this
// session started shows as "will fail" before the operator types "yes", and
// not only when the step runs. It uses the same non-interactive probe with a
// time limit that planJoinSkip uses. A cluster that is not reachable shows
// no conflict.
func planClusterConflict(cfg config.Config, keys ...string) (string, bool) {
	if _, err := checkClusterVersions(cfg, keys); err != nil {
		return "will fail - " + err.Error(), true
	}
	return "", false
}

// planApplyKubeOvn never applies anything to a live cluster, for the same
// reason as planApplyManifests below. It only reads, for
// planClusterConflict.
func planApplyKubeOvn(cfg config.Config) string {
	if line, ok := planConfigReadProblem(); ok {
		return line
	}
	if line, ok := planClusterConflict(cfg, "versions.kubeovn"); ok {
		return line
	}
	if server := k3s.NodeMembership(os.ReadFile).JoinServer; server != "" {
		return "will run - labels this node kube-ovn/role=master and adds it to ovn-central (cluster at " + server + ")"
	}
	return "will run - creates the kube-ovn and kube-ovn-crds HelmCharts, or patches only spec.version of the existing ones; updates the kube-ovn HelmChartConfig when the control-plane nodes changed; waits for kube-ovn to become healthy"
}

// prepareK3sStepKeys are the cluster-scoped components that "Applying
// manifests" applies. skipWhenJoining and planJoinSkip use them to check "is
// there really an upgrade here?". The storage engine is not in the list. It
// has no version of its own. A change of engine is already blocked on a node
// with a prepared disk (the Locked function of storage.engine), and refused
// when the cluster has a different engine (prepareStorageStep in
// storage.go).
//
// There is no list like this for "Applying kube-ovn", on purpose. That step
// is never skipped on a joining node. See applyKubeOvnStep.
var prepareK3sStepKeys = []string{"versions.multus", "versions.kubevirt", "versions.cdi", "versions.aileron"}

// applyKubeOvnStep runs on each node, joining or not. It is the one
// cluster-wide step with no join skip.
//
// On a fresh cluster it creates the HelmChartConfig kube-system/kube-ovn
// with masterNodes (the live list of control-plane nodes), then the kube-ovn
// HelmChart from the full manifest, and then the kube-ovn-crds HelmChart. It
// labels those nodes kube-ovn/role=master.
//
// When the kube-ovn HelmChart exists, stabilizer shares it, so this step
// never rewrites it: it patches spec.version only. masterNodes is in the
// HelmChartConfig, which only ruddervirt-setup writes. When a node joined,
// the step labels the nodes and applies the HelmChartConfig with the new
// list. That sets the ovn-central replica count and NODE_IPS, so the joining
// node becomes a raft member. See syncKubeOvnMasterNodes in internal/k3s.
//
// A skip of this step on a joining node is the worst possible error: the
// node never joins ovn-central. An apply when nothing changed writes nothing
// and starts no helm job.
func applyKubeOvnStep(cfg config.Config, ch chan<- installsteps.StepMsg) {
	const label = "Applying kube-ovn"
	if server := joiningCluster(); server != "" {
		ch <- stepOutputMsg(fmt.Sprintf(
			"Joining the existing cluster at %s - applying kube-ovn masterNodes so this node joins ovn-central's raft", server))
	}
	if _, err := checkClusterVersions(cfg, []string{"versions.kubeovn"}); err != nil {
		ch <- stepDoneMsg{Label: label, Err: err}
		return
	}
	kubeOvnVersion := resolveKubeOvnVersion(cfg)
	err := k3s.ApplyKubeOvnStep(ch, wrapStepOutput, config.WritePrivileged, cfg.Network.PodCIDR, cfg.Network.SvcCIDR, kubeOvnVersion)
	ch <- stepDoneMsg{Label: label, Err: err}
}

func prepareK3sStep(cfg config.Config, ch chan<- installsteps.StepMsg) {
	const label = "Applying manifests"
	live, err := checkClusterVersions(cfg, prepareK3sStepKeys)
	if err != nil {
		ch <- stepDoneMsg{Label: label, Err: err}
		return
	}
	if skipWhenJoining(label, prepareK3sStepKeys, cfg, live, ch) {
		return
	}

	aileronVersion := resolveAileronVersion(cfg)
	multusVersion := resolveMultusVersion(cfg)
	kubevirtVersion := resolveKubeVirtVersion(cfg)
	cdiVersion := resolveCDIVersion(cfg)

	err = k3s.PrepareK3sStep(
		ch, wrapStepOutput, config.WritePrivileged,
		cfg.Storage.Engine, cfg.System.AileronUIEnabled, aileronVersion, multusVersion,
		kubevirtVersion, cdiVersion,
		stabilizerChartPresent, applyAileron,
	)
	ch <- stepDoneMsg{Label: label, Err: err}
}

// planApplyManifests never uses a live cluster for most of what this step
// does, on purpose. There can be no k3s API to ask yet (for example on the
// first install, before k3s starts). Each part is a HelmChart object, and an
// apply of a HelmChart that did not change is a fast no-op for
// helm-controller.
func planApplyManifests(cfg config.Config) string {
	if line, ok := planClusterConflict(cfg, prepareK3sStepKeys...); ok {
		return line
	}
	if line, ok := planJoinSkip(cfg, prepareK3sStepKeys...); ok {
		return line
	}
	kubevirtVersion := resolveKubeVirtVersion(cfg)
	cdiVersion := resolveCDIVersion(cfg)
	return fmt.Sprintf(
		"will run - applies storage; creates the KubeVirt %s, CDI %s, multus-crd, and Multus %s HelmCharts, or patches only spec.version of an existing one (a kubectl-applied KubeVirt or CDI is left for stabilizer adoption); Aileron unless a \"stabilizer\" HelmChart already manages it",
		kubevirtVersion, cdiVersion, resolveMultusVersion(cfg),
	)
}

// k3sVersionsFetchedMsg carries the result of fetchK3sVersions back into
// Update. The fetch runs as a tea.Cmd, not synchronously in initialModel, so
// a slow or unreachable network does not delay the first draw of the TUI.
type k3sVersionsFetchedMsg struct {
	versions []string
}

func fetchK3sVersionsCmd() tea.Cmd {
	return func() tea.Msg {
		versions, _ := k3s.FetchK3sVersions() // A failure is not an error. The picker then has no options.
		return k3sVersionsFetchedMsg{versions: versions}
	}
}
