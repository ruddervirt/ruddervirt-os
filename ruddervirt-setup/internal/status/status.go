// SPDX-License-Identifier: GPL-3.0-only

// Package status fetches the data for the "Services" and "System" summaries
// of the home screen. It probes systemd and kubectl, and it has no rendering
// or model code. The display code is in internal/tui/render.go, because
// domain packages must never import internal/tui. See the doc comment of
// that file.
package status

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/k3s"
	"ruddervirt-setup/internal/storage"
)

// StatusCheckTimeout is the time limit for each check below. It is short, so
// a slow or unreachable API does not make the home screen look stuck. These
// checks run as a background tea.Cmd. It is longer than the --timeout=1s of
// each kubectl call, so the startup and TLS time of the process alone does
// not look like a cancelled failure. It is exported, because
// aileron_bridge.go in package main (stabilizerChartPresent) also needs it.
const StatusCheckTimeout = 5 * time.Second

// ServiceStatus is one row of the "Services" summary of the home screen.
type ServiceStatus struct {
	Name  string
	State string
}

// nonInteractiveSucceeds runs a non-interactive command with a time limit
// and reports only whether it exited with success. Each check below needs
// this plain probe for existence or readiness.
func nonInteractiveSucceeds(name string, args ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), StatusCheckTimeout)
	defer cancel()
	return exec.RunNonInteractive(ctx, name, args...).Run() == nil
}

// K3sServiceActive reports whether the k3s.service systemd unit is active.
//
// Each kubectl call must check this first. It is not only an optimization.
// Before k3s is installed, /usr/local/bin/k3s is a placeholder text file
// with no `#!` shebang (see server.bu). The ENOEXEC fallback of the POSIX
// shell runs it as an empty script. Thus `kubectl`, which runs through that
// wrapper, reports a false success, and not "k3s not found". The check of
// k3s.service prevents a wrong result from the placeholder.
//
// It is exported, because adopt.go in internal/stabilizer and
// stabilizer_bridge.go in package main also need it.
func K3sServiceActive() bool {
	return nonInteractiveSucceeds("/usr/bin/systemctl", "is-active", "--quiet", "k3s.service")
}

// HaveNonInteractiveSudo reports whether a cached sudo ticket lets the
// checks of nonInteractiveSucceeds run kubectl and systemctl. If not (a new
// boot or an expired ticket), each check below fails in the same way. Thus
// callers report "unknown" immediately and do not wait for each timeout. It
// is exported, because aileron_bridge.go in package main
// (stabilizerChartPresent) also needs it.
func HaveNonInteractiveSudo() bool {
	if os.Getuid() == 0 {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), StatusCheckTimeout)
	defer cancel()
	return exec.DefaultRunner.Run(ctx, "sudo", "-n", "true") == nil
}

// FetchServiceStatuses is the synchronous body of fetchServiceStatusesCmd in
// package main. It is a separate function, so code can call it without a
// running tea.Program, for example in tests. If the operator never ran
// "configure", it returns nil and does not probe systemctl or kubectl,
// because a new system has nothing useful to report.
//
// engine is cfg.Storage.Engine. configSaved and stabilizerPresent come from
// the caller (config.ConfigSaved and stabilizerChartPresent in
// aileron_bridge.go), because this package cannot import package main. See
// the fetchServiceStatuses adapter in package main.
func FetchServiceStatuses(engine string, configSaved func() bool, stabilizerPresent func() bool) []ServiceStatus {
	if !configSaved() {
		return nil
	}

	names := []string{"k3s", "kube-ovn", fmt.Sprintf("storage (%s)", engine), "kubevirt", "aileron"}

	unknown := func() []ServiceStatus {
		out := make([]ServiceStatus, len(names))
		for i, n := range names {
			out[i] = ServiceStatus{Name: n, State: "unknown"}
		}
		return out
	}

	// There is no cached sudo ticket. Each check fails in the same way and
	// uses all of StatusCheckTimeout, so report "unknown" now.
	if !HaveNonInteractiveSudo() {
		return unknown()
	}

	const kubectlBin = "/usr/local/bin/kubectl"

	if !K3sServiceActive() {
		out := unknown()
		out[0].State = "not running"
		for i := 1; i < len(out); i++ {
			out[i].State = "not running"
		}
		return out
	}

	statuses := []ServiceStatus{{Name: "k3s", State: "running"}}

	// This probe asks for each workload whether its live pods are Ready. It
	// does not use `rollout status`, which waitForKubeOvnHealthy in k3s.go
	// uses at install time. The two look the same, but they are not, and
	// only the install path can safely ask about rollouts.
	//
	// A graceful node shutdown (shutdownGracePeriod, /etc/kubelet.config)
	// makes kubelet reject each pod that the controllers create again during
	// the shutdown. kubelet marks each pod Failed/NodeShutdown. One reboot
	// can leave more than 100 of these corpses (dead pods), and nothing
	// removes them at the default terminated-pod-gc-threshold of k3s.
	//
	// Then the DaemonSet status stays wrong. The DaemonSet controller grades
	// a node by the pod that sorts first by creation time, and it does not
	// filter out terminated pods. Thus .status.numberAvailable, which
	// `rollout status` reads, can stay at 0 while the real pod is Ready.
	// Deployments do not have this problem, because the ReplicaSet
	// controller filters its pod list with FilterActivePods first. Thus the
	// problem hit the two DaemonSets here, and a healthy CNI showed as "not
	// ready" until the next reinstall.
	//
	// status.phase=Running removes the corpses. The check still fails safe.
	// A component that is really down has no Running pods, and `kubectl
	// wait` exits with an error ("no matching resources found"). It does not
	// pass on an empty set.
	kubeOvnReady := true
	for _, w := range k3s.KubeOvnCoreWorkloads {
		if !nonInteractiveSucceeds(kubectlBin, "-n", "kube-system", "wait", "--for=condition=Ready",
			"pod", "-l", "app="+w.Selector, "--field-selector=status.phase=Running", "--timeout=1s") {
			kubeOvnReady = false
			break
		}
	}
	statuses = append(statuses, ServiceStatus{Name: "kube-ovn", State: readyState(kubeOvnReady)})

	statuses = append(statuses, ServiceStatus{
		Name:  fmt.Sprintf("storage (%s)", engine),
		State: readyState(storageEngineReady(kubectlBin, engine)),
	})

	// The KubeVirt and CDI operators set condition=Available after the full
	// rollout. Both must be true for the combined "kubevirt" row here.
	kubevirtReady := nonInteractiveSucceeds(kubectlBin, "-n", "kubevirt", "wait", "--for=condition=Available", "kubevirt/kubevirt", "--timeout=1s") &&
		nonInteractiveSucceeds(kubectlBin, "wait", "--for=condition=Available", "cdi/cdi", "--timeout=1s")
	statuses = append(statuses, ServiceStatus{Name: "kubevirt", State: readyState(kubevirtReady)})

	statuses = append(statuses, ServiceStatus{Name: "aileron", State: readyState(AileronReady(kubectlBin))})

	// This row shows only for an install that stabilizer manages (see
	// stabilizerPresent, and stabilizerChartPresent in aileron_bridge.go). A
	// plain self-hosted node has no "stabilizer" Deployment. A wait for it
	// on all nodes shows "not ready" forever for those nodes.
	if stabilizerPresent() {
		statuses = append(statuses, ServiceStatus{Name: "stabilizer", State: readyState(stabilizerReady(kubectlBin))})
	}

	return statuses
}

// stabilizerReady reports whether the stabilizer Deployment is Available. It
// is in the same ruddervirt-system namespace as the Aileron Deployment.
func stabilizerReady(kubectlBin string) bool {
	return nonInteractiveSucceeds(kubectlBin, "-n", "ruddervirt-system", "wait", "--for=condition=Available", "deployment.apps/stabilizer", "--timeout=1s")
}

// AileronReady reports whether Aileron is running, not only whether the
// install of ruddervirt-setup succeeded. A wait for the
// "helm-install-aileron" Job (applyAileron, aileron_bridge.go) shows only
// that install. After a "stabilizer" HelmChart manages Aileron, that Job can
// be gone, and the result is "not ready" forever. A wait for the Deployment
// directly (in ruddervirt-system, the targetNamespace of
// aileron-helmchart.yaml) works in both cases, for each chart that installed
// it.
//
// It is exported, because adopt.go in internal/stabilizer and
// stabilizer_bridge.go in package main also need it.
func AileronReady(kubectlBin string) bool {
	return nonInteractiveSucceeds(kubectlBin, "-n", "ruddervirt-system", "wait", "--for=condition=Available", "deployment.apps/aileron", "--timeout=1s")
}

// storageEngineReady uses the same readiness signal for each engine as
// applyStorageEngine in internal/k3s. It probes once and does not wait.
func storageEngineReady(kubectlBin, engine string) bool {
	switch engine {
	case "rook-ceph":
		return nonInteractiveSucceeds(kubectlBin, "-n", "rook-ceph", "wait", "--for=condition=Ready", "cephcluster/rook-ceph", "--timeout=1s")
	case "longhorn":
		return nonInteractiveSucceeds(kubectlBin, "-n", "longhorn-system", "wait", "--for=condition=Ready", "pods", "--all", "--timeout=1s")
	case "openebs":
		return nonInteractiveSucceeds(kubectlBin, "-n", "openebs", "wait", "--for=condition=Ready", "pods", "--all", "--timeout=1s")
	default:
		return false
	}
}

// storageEngineCapacity asks the storage engine how much space is free for
// VM data. statfs("/") is not correct for this. For rook-ceph, there is no
// root file system to measure, because the bluestore OSDs use the raw
// partition directly and never mount it.
func storageEngineCapacity(kubectlBin, engine string) (freeGiB, totalGiB float64, ok bool) {
	switch engine {
	case "rook-ceph":
		return cephClusterCapacity(kubectlBin)
	case "longhorn":
		return longhornCapacity(kubectlBin)
	case "openebs":
		return openebsVGCapacity()
	default:
		return 0, 0, false
	}
}

// cephClusterCapacity reads the capacity summary of the CephCluster CR. The
// rook operator fills status.ceph.capacity from `ceph df` at intervals, so
// one kubectl get is sufficient.
func cephClusterCapacity(kubectlBin string) (freeGiB, totalGiB float64, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), StatusCheckTimeout)
	defer cancel()
	out, err := exec.RunNonInteractive(ctx, kubectlBin, "get", "cephcluster", "-n", "rook-ceph", "rook-ceph",
		"-o", "jsonpath={.status.ceph.capacity.bytesAvailable} {.status.ceph.capacity.bytesTotal}").Output()
	if err != nil {
		return 0, 0, false
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 {
		return 0, 0, false
	}
	avail, err1 := strconv.ParseFloat(fields[0], 64)
	total, err2 := strconv.ParseFloat(fields[1], 64)
	if err1 != nil || err2 != nil || total == 0 {
		return 0, 0, false
	}
	return avail / bytesPerGiB, total / bytesPerGiB, true
}

// longhornNodeList holds the few fields of the nodes.longhorn.io CR that
// longhornCapacity needs. The disks of each node report capacity under
// status.diskStatus. The function adds them for all nodes and disks to get a
// cluster-wide total.
type longhornNodeList struct {
	Items []struct {
		Status struct {
			DiskStatus map[string]struct {
				StorageAvailable int64 `json:"storageAvailable"`
				StorageMaximum   int64 `json:"storageMaximum"`
			} `json:"diskStatus"`
		} `json:"status"`
	} `json:"items"`
}

func longhornCapacity(kubectlBin string) (freeGiB, totalGiB float64, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), StatusCheckTimeout)
	defer cancel()
	out, err := exec.RunNonInteractive(ctx, kubectlBin, "get", "nodes.longhorn.io", "-n", "longhorn-system", "-o", "json").Output()
	if err != nil {
		return 0, 0, false
	}
	var list longhornNodeList
	if err := json.Unmarshal(out, &list); err != nil {
		return 0, 0, false
	}
	var freeBytes, totalBytes int64
	for _, item := range list.Items {
		for _, disk := range item.Status.DiskStatus {
			freeBytes += disk.StorageAvailable
			totalBytes += disk.StorageMaximum
		}
	}
	if totalBytes == 0 {
		return 0, 0, false
	}
	return float64(freeBytes) / bytesPerGiB, float64(totalBytes) / bytesPerGiB, true
}

// openebsVGCapacity reads the size and the data usage of the LVM thin pool.
//
// vg_free and vg_size (the space in the VG that is not allocated) are wrong
// for a thin pool. prepareOpenEBSDevice allocates 95% of the VG to the pool
// at the start. Thus vg_free shows about 5% free on a new install, for any
// real usage. The data_percent of the pool LV shows the real usage, and
// lv_size (95% of the VG) is the real limit for VM data.
//
// The LVM LocalPV CSI driver has no capacity API, and the VG is already on
// this host, so no cluster call is necessary. --units b asks for exact
// bytes, so the binary or decimal meaning of GiB and GB does not matter.
// data_percent is not a size field, so --units does not change it.
func openebsVGCapacity() (freeGiB, totalGiB float64, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), StatusCheckTimeout)
	defer cancel()
	out, err := exec.RunNonInteractive(ctx, storage.LvsBin, "--noheadings", "--units", "b", "--nosuffix", "-o", "lv_size,data_percent", storage.OpenebsVGName+"/"+storage.OpenebsThinPoolLV).Output()
	if err != nil {
		return 0, 0, false
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 {
		return 0, 0, false
	}
	sizeBytes, err1 := strconv.ParseFloat(fields[0], 64)
	dataPercent, err2 := strconv.ParseFloat(fields[1], 64)
	if err1 != nil || err2 != nil || sizeBytes == 0 {
		return 0, 0, false
	}
	totalGiB = sizeBytes / bytesPerGiB
	freeGiB = totalGiB * (1 - dataPercent/100)
	return freeGiB, totalGiB, true
}

func readyState(ready bool) string {
	if ready {
		return "ready"
	}
	return "not ready"
}
