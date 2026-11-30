// SPDX-License-Identifier: GPL-3.0-only

package status

import (
	"context"
	"strings"

	"ruddervirt-setup/internal/exec"
)

// ClusterComponentVersions reports the version that each cluster-wide
// component runs. It reads the versions from the cluster, not from the
// ruddervirt-setup.yaml of this node.
//
// This is important, because each component here applies to the full
// cluster, but ruddervirt-setup.yaml is different on each node. Thus the two
// become different as soon as a cluster has more than one node:
//
//   - A node that joined an existing cluster has the default versions of its
//     installer image. Those defaults are not related to what the cluster
//     runs, so to show them as the current versions is wrong.
//   - After an upgrade from one node, the configuration of each other node
//     is old. On its next Apply, that node applies its older version again,
//     which is a downgrade.
//
// Because the versions come from the cluster, a cluster-wide upgrade is safe
// from any node. The cluster, not the configuration file of a node, is the
// source of truth. Each node gets the change the next time it looks (see
// versions.NewerVersion for the merge rule).
//
// An empty field means "not known". The component is not installed yet, the
// API was not reachable, or the version has an unexpected shape. Each caller
// must treat it as "no information" and not as a version, and must use the
// configured value of this node.
type ClusterComponentVersions struct {
	// Reachable is false when k3s does not run on this node, so nothing
	// below was tried. It separates "the cluster says that these components
	// are not installed" from "we did not ask".
	Reachable bool

	KubeOVN  string
	Multus   string
	KubeVirt string
	CDI      string
	Aileron  string

	// KubeVirtAwaitingAdoption and CDIAwaitingAdoption are true when the
	// operator reports a version but there is no HelmChart: an older
	// ruddervirt-setup installed it with kubectl apply, and stabilizer has
	// not adopted it yet. KubeVirt and CDI then hold the operator version.
	KubeVirtAwaitingAdoption bool
	CDIAwaitingAdoption      bool

	// NotAbort holds the HelmChart name (kube-ovn, multus, kubevirt, cdi)
	// of each component HelmChart whose spec.failurePolicy is not "abort".
	// ruddervirt-setup does not upgrade such a HelmChart (see
	// components.PlanVersionPatch). A multus HelmChart from an older
	// ruddervirt-setup has no failurePolicy. The value is the live policy,
	// "" when it is not set.
	NotAbort map[string]string
}

// clusterVersionTag runs a non-interactive `kubectl get ... -o jsonpath=...`
// with a time limit. It changes the result into the tag shape with a leading
// "v" that the configuration and the version pickers of ruddervirt-setup
// use.
//
// This change is necessary, not only cosmetic. The three HelmChart
// components store the tag in different ways. kube-ovn and multus get the
// configured value with no change (for example "v1.15.32"). The Aileron
// chart version has no "v", because a Helm chart version must be plain
// semver (see aileron.ApplyAileron). The function adds the "v" if it is
// missing, so both shapes become one form. Then versions.CompareSemver can
// compare a version from the cluster with a configured version.
func clusterVersionTag(kubectlBin string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), StatusCheckTimeout)
	defer cancel()
	out, err := exec.RunNonInteractive(ctx, kubectlBin, args...).Output()
	if err != nil {
		return ""
	}
	return normalizeVersionTag(string(out))
}

// clusterHelmChartVersion returns spec.version of the HelmChart
// kube-system/name, with only whitespace removed. It is "" when the
// HelmChart is missing or the API cannot be read. When the HelmChart exists
// and its spec.failurePolicy is not "abort", it also records the policy in
// v.NotAbort.
func clusterHelmChartVersion(kubectlBin, name string, v *ClusterComponentVersions) string {
	ctx, cancel := context.WithTimeout(context.Background(), StatusCheckTimeout)
	defer cancel()
	out, err := exec.RunNonInteractive(ctx, kubectlBin, "-n", "kube-system", "get", "helmchart.helm.cattle.io", name,
		"-o", `jsonpath={.spec.version}{"\t"}{.spec.failurePolicy}`).Output()
	if err != nil {
		return ""
	}
	version, policy := parseHelmChartVersionPolicy(string(out))
	if version != "" && policy != "abort" {
		if v.NotAbort == nil {
			v.NotAbort = map[string]string{}
		}
		v.NotAbort[name] = policy
	}
	return version
}

// parseHelmChartVersionPolicy splits the "version<TAB>failurePolicy" output
// of clusterHelmChartVersion. It is separate, so tests do not need a
// cluster.
func parseHelmChartVersionPolicy(out string) (version, policy string) {
	version, policy, _ = strings.Cut(out, "\t")
	return strings.TrimSpace(version), strings.TrimSpace(policy)
}

// normalizeVersionTag removes whitespace from a jsonpath result and adds the
// leading "v" if it is missing. Thus a version from the cluster compares
// directly with a configured version. It is separate from clusterVersionTag,
// so tests do not need a cluster.
func normalizeVersionTag(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	return v
}

// FetchClusterComponentVersions reads the running version of each
// cluster-wide component from the live cluster. It is synchronous, and each
// probe has the time limit StatusCheckTimeout, like FetchServiceStatuses.
// Callers run it as a background tea.Cmd, never on the render path.
//
// It runs only if K3sServiceActive is true, for the reason in the comment of
// that function. Before k3s is installed, the kubectl wrapper runs a
// placeholder file with no shebang. The ENOEXEC fallback of the POSIX shell
// then makes each `kubectl get` exit with 0 and no output. Without this
// check, a new node reads each component as "". That is not a problem here,
// because "" means "unknown". But the same false success is a real risk for
// callers that use Reachable, so this check stays, like in each other
// kubectl probe in this package.
func FetchClusterComponentVersions(kubectlBin string) ClusterComponentVersions {
	if !K3sServiceActive() || !HaveNonInteractiveSudo() {
		return ClusterComponentVersions{}
	}

	v := ClusterComponentVersions{Reachable: true}

	// The component HelmCharts (kube-ovn, multus, kubevirt, cdi) are shared
	// with stabilizer, which upgrades them too. Their live spec.version is
	// the truth, so it is read as it is, with no "v" added: it is a chart
	// version from the stabilizer catalog, for example "1.9.1+fix.1" or
	// "4.3.204". It is the declared version, not the rolled-out version, on
	// purpose: it is the value that the next change starts from.
	v.KubeOVN = clusterHelmChartVersion(kubectlBin, "kube-ovn", &v)
	v.Multus = clusterHelmChartVersion(kubectlBin, "multus", &v)
	v.Aileron = clusterVersionTag(kubectlBin, "-n", "kube-system", "get", "helmchart.helm.cattle.io", "aileron",
		"-o", "jsonpath={.spec.version}")

	// KubeVirt and CDI have a HelmChart on a fresh install. An older
	// ruddervirt-setup installed them with kubectl apply, so such a box has
	// no HelmChart until stabilizer adopts them. Then the operator CR is the
	// only source of the running version. The resource names are the same
	// as in the readiness probes in status.go.
	v.KubeVirt = clusterHelmChartVersion(kubectlBin, "kubevirt", &v)
	if v.KubeVirt == "" {
		v.KubeVirt = clusterVersionTag(kubectlBin, "-n", "kubevirt", "get", "kubevirt", "kubevirt",
			"-o", "jsonpath={.status.observedKubeVirtVersion}")
		v.KubeVirtAwaitingAdoption = v.KubeVirt != ""
	}
	v.CDI = clusterHelmChartVersion(kubectlBin, "cdi", &v)
	if v.CDI == "" {
		v.CDI = clusterVersionTag(kubectlBin, "get", "cdi", "cdi",
			"-o", "jsonpath={.status.observedVersion}")
		v.CDIAwaitingAdoption = v.CDI != ""
	}

	return v
}
