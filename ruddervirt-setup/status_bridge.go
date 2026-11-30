// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/components"
	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/status"
)

// kubectlBinPath is the path that fetchServiceStatuses uses. It is its own
// constant, because several files in package main need it (the stabilizer
// TUI and CLI screens, app.go). internal/status and internal/k3s each have
// their own local copy, because this codebase does not share one kubectl
// path constant across packages.
const kubectlBinPath = "/usr/local/bin/kubectl"

// serviceStatusRefreshInterval is how often the "Services" summary of the
// home screen polls again while it shows. It is long enough that all checks
// (each up to status.StatusCheckTimeout) finish before the next poll starts.
// It is short enough that a state change shows without the operator leaving
// the screen and coming back.
const serviceStatusRefreshInterval = 15 * time.Second

// serviceStatusTickMsg starts each refresh of fetchServiceStatuses. See
// tickServiceStatusCmd.
type serviceStatusTickMsg time.Time

// tickServiceStatusCmd schedules the next refresh. It repeats itself through
// the serviceStatusTickMsg case in Update. That case fetches again only
// while m.current == screenMenu, but it always schedules the next tick, on
// any screen. Thus the ticks continue in the background, and no screen
// change needs to start them again.
func tickServiceStatusCmd() tea.Cmd {
	return tea.Tick(serviceStatusRefreshInterval, func(t time.Time) tea.Msg {
		return serviceStatusTickMsg(t)
	})
}

// serviceStatusRenderInterval starts a tick that only draws the screen
// again. It is separate from serviceStatusRefreshInterval, which fetches
// again. bubbletea calls View() only after it handles a message, and the
// menu screen otherwise gets only the 15-second refresh tick, which draws
// when each fetch completes. Without this tick, "updated Xs ago" draws one
// time near zero and then stays the same for the rest of the cycle. It does
// not count up.
const serviceStatusRenderInterval = 1 * time.Second

// serviceStatusRenderTickMsg carries no data. It only makes Update return a
// new tea.Cmd, so bubbletea draws again, and the time.Since call of the
// "updated Xs ago" hint uses the current time.
type serviceStatusRenderTickMsg time.Time

// tickServiceStatusRenderCmd repeats itself like tickServiceStatusCmd. It
// always schedules the next tick, on any screen, for the same reason, so no
// screen change needs to start it again.
func tickServiceStatusRenderCmd() tea.Cmd {
	return tea.Tick(serviceStatusRenderInterval, func(t time.Time) tea.Msg {
		return serviceStatusRenderTickMsg(t)
	})
}

// serviceStatusMsg carries the result of fetchServiceStatusesCmd back into
// Update. Like k3sVersionsFetchedMsg, the fetch runs as a tea.Cmd and never
// synchronously.
type serviceStatusMsg struct {
	statuses []status.ServiceStatus
}

// fetchServiceStatuses and fetchServiceStatusesCmd connect
// internal/status.FetchServiceStatuses, which does not use config.Config, to
// the rest of package main. k3s_bridge.go and kubevirt_bridge.go use the
// same pattern.
func fetchServiceStatuses(cfg config.Config) []status.ServiceStatus {
	return status.FetchServiceStatuses(cfg.Storage.Engine, config.ConfigSaved, stabilizerChartPresent)
}

// fetchServiceStatusesCmd does not fail on errors, like fetchK3sVersionsCmd
// and fetchAileronVersionsCmd. A slow or unreachable cluster only makes the
// status rows show "unknown", and does not block the TUI.
//
// It removes the storage row before the home screen gets the list.
// fetchServiceStatuses still calculates the row, because
// waitForServicesReadyStep needs the real signal. But the "wait
// --for=condition=Ready pods --all" check of that row is not reliable enough
// to show without a request. It can report "not ready" when all pods are
// healthy, for example under timing pressure, and the operator cannot do
// anything about it from this screen.
func fetchServiceStatusesCmd(cfg config.Config) tea.Cmd {
	return func() tea.Msg {
		statuses := fetchServiceStatuses(cfg)
		display := make([]status.ServiceStatus, 0, len(statuses))
		for _, st := range statuses {
			if strings.HasPrefix(st.Name, "storage (") {
				continue
			}
			display = append(display, st)
		}
		return serviceStatusMsg{statuses: display}
	}
}

// hostStatsMsg carries the result of fetchHostStatsCmd back into Update.
// sample is the raw /proc/stat reading that internal/status.FetchHostStats
// took to calculate stats.CPUPercent. The model keeps it (prevCPUSample), so
// the next fetch has a base to compare with.
type hostStatsMsg struct {
	stats  status.HostStats
	sample status.CPUSample
}

func fetchHostStatsCmd(cfg config.Config, prevSample status.CPUSample) tea.Cmd {
	return func() tea.Msg {
		stats, sample := status.FetchHostStats(cfg.Storage.Engine, prevSample, config.ConfigSaved)
		return hostStatsMsg{stats: stats, sample: sample}
	}
}

// clusterComponentVersionsMsg carries the result of
// fetchClusterComponentVersionsCmd back into Update. Like
// k3sVersionsFetchedMsg and stabilizerDetectedMsg, the fetch runs as a
// tea.Cmd and never synchronously.
type clusterComponentVersionsMsg struct {
	versions map[string]string
	// awaitingAdoption is config.VersionCache.AwaitingAdoption.
	awaitingAdoption map[string]bool
	// notAbort is config.VersionCache.NotAbort.
	notAbort map[string]string
}

// clusterComponentVersionsByFieldKey maps the probe result of
// internal/status to config.SettingField keys. config.VersionCache uses that
// form, and each picker and display path finds a version by that key.
//
// The mapping is here, in the wiring layer of package main, on purpose.
// internal/status knows how to ask the cluster, and internal/config owns the
// field keys. Neither needs to know the words of the other to do its own
// work. The function leaves out an entry and does not set it to empty. For
// clusterVersionFloor, a missing key means "unknown", but an empty string is
// a value that it must handle as a special case.
func clusterComponentVersionsByFieldKey(v status.ClusterComponentVersions) map[string]string {
	out := map[string]string{}
	for key, version := range map[string]string{
		"versions.kubeovn":  v.KubeOVN,
		"versions.multus":   v.Multus,
		"versions.kubevirt": v.KubeVirt,
		"versions.cdi":      v.CDI,
		"versions.aileron":  v.Aileron,
	} {
		if version != "" {
			out[key] = version
		}
	}
	return out
}

// awaitingAdoptionByFieldKey maps the KubeVirt and CDI adoption flags of the
// probe to config.SettingField keys, like clusterComponentVersionsByFieldKey.
func awaitingAdoptionByFieldKey(v status.ClusterComponentVersions) map[string]bool {
	out := map[string]bool{}
	if v.KubeVirtAwaitingAdoption {
		out["versions.kubevirt"] = true
	}
	if v.CDIAwaitingAdoption {
		out["versions.cdi"] = true
	}
	return out
}

// notAbortByFieldKey maps the failurePolicy result of the probe (by
// HelmChart name) to config.SettingField keys, like
// clusterComponentVersionsByFieldKey.
func notAbortByFieldKey(v status.ClusterComponentVersions) map[string]string {
	out := map[string]string{}
	for key, comp := range config.ComponentFieldKeys {
		if policy, ok := v.NotAbort[components.MustGet(comp).HelmChart]; ok {
			out[key] = policy
		}
	}
	return out
}

// fetchClusterComponentVersionsCmd reads the running version of each
// cluster-wide component from the live cluster. It does not fail on errors,
// and Init() starts it, like detectStabilizerCmd. If the API is not
// reachable, the map stays empty. Each user of the map already treats an
// empty map as "use the configured value of this node".
func fetchClusterComponentVersionsCmd() tea.Cmd {
	return func() tea.Msg {
		v := status.FetchClusterComponentVersions(kubectlBinPath)
		return clusterComponentVersionsMsg{
			versions:         clusterComponentVersionsByFieldKey(v),
			awaitingAdoption: awaitingAdoptionByFieldKey(v),
			notAbort:         notAbortByFieldKey(v),
		}
	}
}

// clusterVersionsReconciledMsg ends reconcileClusterVersionsCmd and carries
// no result. See that function.
type clusterVersionsReconciledMsg struct{}

// reconcileClusterVersionsCmd saves cfg after
// config.ReconcileClusterVersions raised an old cluster-scoped version to
// the version that the cluster runs.
//
// It does not use saveSettingCmd, on purpose. The settingsSavedMsg of
// saveSettingCmd sets or clears the feedback line that the Settings and
// Update screens share. This save runs in the background, and nobody waits
// for it. It must never remove an error that the operator reads, or show an
// error that the operator cannot explain.
//
// The save error is dropped on purpose. The merge is already in effect in
// memory, so this session applies the correct versions in both cases, and
// the next start probes the cluster and tries again. Without this, a
// read-only /etc shows an unexplained error on each boot.
func reconcileClusterVersionsCmd(cfg config.Config) tea.Cmd {
	return func() tea.Msg {
		_ = config.SaveConfig(cfg, config.ConfigPath)
		return clusterVersionsReconciledMsg{}
	}
}
