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

	// The three k3s HelmChart CRs (helm.cattle.io/v1) hold the version that
	// the chart must install in spec.version. That is the declared version,
	// not the rolled-out version. If a helm-install Job is running or
	// failed, the value is ahead of the real state. This is on purpose. It
	// is the value that ruddervirt-setup wrote and can apply again, so it is
	// the correct value to merge with the configuration of a node. The
	// Aileron row already shows the applied and the declared versions for
	// the case where stabilizer manages Aileron (see
	// UpdateModel.ViewVersions).
	v.KubeOVN = clusterVersionTag(kubectlBin, "-n", "kube-system", "get", "helmchart.helm.cattle.io", "kube-ovn",
		"-o", "jsonpath={.spec.version}")
	v.Multus = clusterVersionTag(kubectlBin, "-n", "kube-system", "get", "helmchart.helm.cattle.io", "multus",
		"-o", "jsonpath={.spec.version}")
	v.Aileron = clusterVersionTag(kubectlBin, "-n", "kube-system", "get", "helmchart.helm.cattle.io", "aileron",
		"-o", "jsonpath={.spec.version}")

	// The operators of KubeVirt and CDI reconcile them, so their status
	// shows what really runs. That is better than a declared value.
	// status.observedKubeVirtVersion and observedVersion change only after
	// the operator finished the rollout of the new version. During an
	// upgrade, they still show the old version. That is the correct answer,
	// and it prevents a record of a half-finished upgrade as done.
	//
	// The resource names are the same as in the readiness probes in
	// status.go. The KubeVirt CR has a namespace (kubevirt/kubevirt), and
	// the CDI CR applies to the full cluster (cdi).
	v.KubeVirt = clusterVersionTag(kubectlBin, "-n", "kubevirt", "get", "kubevirt", "kubevirt",
		"-o", "jsonpath={.status.observedKubeVirtVersion}")
	v.CDI = clusterVersionTag(kubectlBin, "get", "cdi", "cdi",
		"-o", "jsonpath={.status.observedVersion}")

	return v
}
