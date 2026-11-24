// SPDX-License-Identifier: GPL-3.0-only

// Package aileron holds the install and status logic for Aileron. It cannot
// use package main. Thus ApplyAileron takes ch, wrap, and write as
// parameters, and StabilizerChartPresent calls internal/status directly.
// aileron_bridge.go in package main has the adapters that narrow Config to
// the installStep{run, plan} shape.
package aileron

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/k3s"
	"ruddervirt-setup/internal/manifests"
	"ruddervirt-setup/internal/network"
	"ruddervirt-setup/internal/status"
	"ruddervirt-setup/internal/versions"
)

// aileronUINodePort is the default value of aileronUI.service.nodePort in
// values.yaml of ghcr.io/ruddervirt/charts/aileron. ruddervirt-setup does
// not let the operator change it, so a fixed value is safe here. It is the
// same value as AILERON_UI_PORT in the Makefile, which `make boot` uses.
const aileronUINodePort = "30806"

// AileronUIURL returns the URL of the Aileron UI for the home screen. It
// returns an empty string if the UI is off or if the address of this node is
// not available now.
func AileronUIURL(uiEnabled bool, netCfg network.NetworkConfig) string {
	if !uiEnabled {
		return ""
	}
	ip, err := network.ResolveLocalIP(netCfg)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("http://%s:%s", ip, aileronUINodePort)
}

// FetchAileronVersions lists the release tags of ruddervirt/aileron from
// GitHub, newest first, for the version picker in Settings. It uses the
// strict vMAJOR.MINOR.PATCH comparison (versions.CompareSemver), because the
// Aileron tags have no +BUILD suffix like the k3s tags.
func FetchAileronVersions() ([]string, error) {
	releases, err := versions.FetchGitHubReleases("ruddervirt/aileron", "aileron releases")
	if err != nil {
		return nil, err
	}

	var tags []string
	for _, r := range releases {
		if r.Draft || r.Prerelease || r.TagName == "" {
			continue
		}
		if _, ok := versions.ParseSemver(r.TagName); !ok {
			continue
		}
		tags = append(tags, r.TagName)
	}
	if len(tags) == 0 {
		return nil, fmt.Errorf("no aileron releases found")
	}

	sort.SliceStable(tags, func(i, j int) bool {
		cmp, ok := versions.CompareSemver(tags[i], tags[j])
		return ok && cmp > 0
	})

	return tags, nil
}

// ApplyAileron puts the version into the __AILERON_VERSION__ placeholder of
// manifests/aileron-helmchart.yaml and applies the HelmChart object that
// results. The version is the release tag without the leading "v", because a
// Helm chart version must be plain semver. Then ApplyAileron waits until the
// install Job of the controller exists and completes.
//
// The k3s helm-controller, which always runs, installs the chart as a Job in
// the cluster. This code never runs a helm binary.
func ApplyAileron(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(path string, data []byte) error, kubectlBin, version string, uiEnabled bool) error {
	const jobNamespace = "kube-system"
	const jobName = "job/helm-install-aileron"

	chartVersion := strings.TrimPrefix(version, "v")

	if err := manifests.RenderAndApply(ch, wrap, write, kubectlBin, "aileron-helmchart.yaml", "aileron-helmchart", []manifests.Placeholder{
		{Token: "__AILERON_VERSION__", Value: chartVersion},
		{Token: "__AILERON_UI_ENABLED__", Value: strconv.FormatBool(uiEnabled)},
	}); err != nil {
		return err
	}

	// The controller creates the install Job asynchronously. Wait until the
	// Job exists, then wait until it finishes.
	return k3s.WaitForHelmInstallJob(ch, wrap, kubectlBin, jobNamespace, jobName, "aileron")
}

// stabilizerHelmChartName is the name of a HelmChart object. If this object
// exists, a different chart owns Aileron, not the chart that
// ruddervirt-setup applies. The HelmChart in
// manifests/aileron-helmchart.yaml has the name "aileron".
const stabilizerHelmChartName = "stabilizer"

// StabilizerChartPresent reports whether a HelmChart object with the name
// stabilizerHelmChartName exists in the cluster. It uses a non-interactive
// kubectl call with a time limit, because a password prompt conflicts with
// the raw terminal mode of bubbletea. `kubectl get --field-selector` exits
// with 0 also when nothing matches, so the function looks at the output.
func StabilizerChartPresent() bool {
	if !status.HaveNonInteractiveSudo() {
		return false
	}
	const kubectlBin = "/usr/local/bin/kubectl"
	ctx, cancel := context.WithTimeout(context.Background(), status.StatusCheckTimeout)
	defer cancel()
	out, err := exec.RunNonInteractive(ctx, kubectlBin, "get", "helmchart", "--all-namespaces",
		"--field-selector", "metadata.name="+stabilizerHelmChartName, "-o", "name").Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) != ""
}
