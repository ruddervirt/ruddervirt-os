// SPDX-License-Identifier: GPL-3.0-only

package stabilizer

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"ruddervirt-setup/internal/stabilizer/settings"
)

// This file is a port of the version-upgrade checks from
// internal/handler/upgrade.go of stabilizer (HandleUpgrade, preflight,
// checkVersionTransition, classifyPins, and buildUpgradePatch). Thus a
// chart-version change through ruddervirt-setup (stabilizer_version_tui.go
// in package main) has exactly the same rules as the upgrade RPC of the
// cloud UI. See the header comment of internal/stabilizer/settings/cli.go
// for why nothing later checks a write to this HelmChart resource again.
//
// It is narrower than the real handler in three ways, on purpose. This keeps
// the tool on the host conservative, and it does not copy each option:
//
//   - It never asks for a downgrade (allowDowngradeRequest is always false
//     below). An operator who must downgrade contacts
//     selfhosted@ruddervirt.com and does not do it from the host.
//   - A real image-pin override (not a release pin) always stops the
//     change. There is no clear_image_pins option here. Only a release pin
//     that is not necessary is masked automatically, with no message, like
//     upstream. This is the usual case, because install.sh wrote these pins
//     on each install in the past.
//   - Settings changes (spec.values) are fully separate, in
//     stabilizer_settings_tui.go and stabilizerSettingsApplySteps. This file
//     changes only spec.version, and the masked image pins that the version
//     change requires.

// maxStabilizerChartVersionLen and stabilizerChartVersionRE are exact copies
// of maxVersionLen and semverRE in upgrade.go of stabilizer. The release CI
// publishes the chart at ${git_tag#v}. Thus plain X.Y.Z, with no leading
// "v", no prerelease suffix, and no build metadata, is the only valid shape.
const maxStabilizerChartVersionLen = 32

var stabilizerChartVersionRE = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

// validateStabilizerTargetVersion is a port of validateTargetVersion.
func validateStabilizerTargetVersion(v string) error {
	if len(v) > maxStabilizerChartVersionLen {
		return fmt.Errorf("version is %d characters; chart versions are plain semver and never exceed %d", len(v), maxStabilizerChartVersionLen)
	}
	if stabilizerChartVersionRE.MatchString(v) {
		return nil
	}
	if strings.HasPrefix(v, "v") && stabilizerChartVersionRE.MatchString(strings.TrimPrefix(v, "v")) {
		return fmt.Errorf("chart versions are plain semver - enter %q, not %q", strings.TrimPrefix(v, "v"), v)
	}
	return fmt.Errorf("invalid chart version %q: expected plain semver X.Y.Z with no leading \"v\", no prerelease suffix and no build metadata", v)
}

// stabilizerChartSemver is a parsed plain-semver chart version. It is
// different from versions.ParseSemver, which requires a "v" prefix (for the
// release tags of k3s, KubeVirt, CDI, and Aileron). A chart version on the
// HelmChart resource never has a "v" prefix.
type stabilizerChartSemver [3]int

func parseStabilizerChartVersion(v string) (stabilizerChartSemver, bool) {
	m := stabilizerChartVersionRE.FindStringSubmatch(v)
	if m == nil {
		return stabilizerChartSemver{}, false
	}
	var out stabilizerChartSemver
	for i := range out {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return stabilizerChartSemver{}, false
		}
		out[i] = n
	}
	return out, true
}

func compareStabilizerChartVersion(a, b stabilizerChartSemver) int {
	for i := range a {
		switch {
		case a[i] > b[i]:
			return 1
		case a[i] < b[i]:
			return -1
		}
	}
	return 0
}

// checkStabilizerVersionTransition is a port of checkVersionTransition. It
// always refuses a cross-major change. It refuses a downgrade unless the
// request and the selfUpgrade.allowDowngrade of the cluster both allow it.
//
// If the current version does not parse (an empty spec.version, or a chart
// from a different install path), it skips both checks. There is nothing
// correct to compare with. A refusal leaves the cluster that most needs a
// known version with no way to get one.
func checkStabilizerVersionTransition(current, target string, allowDowngradeRequest, allowDowngradeCluster bool) error {
	cur, ok := parseStabilizerChartVersion(current)
	if !ok {
		return nil
	}
	// validateStabilizerTargetVersion already validated target, so this
	// cannot fail in practice. But treat a parse failure as "nothing to
	// compare" and do not panic on a zero value.
	tgt, ok := parseStabilizerChartVersion(target)
	if !ok {
		return nil
	}

	if cur[0] != tgt[0] {
		return fmt.Errorf("cannot change the major version from %s to %s in ruddervirt-setup. Contact selfhosted@ruddervirt.com", current, target)
	}
	if compareStabilizerChartVersion(tgt, cur) >= 0 {
		return nil
	}
	if !allowDowngradeRequest || !allowDowngradeCluster {
		return fmt.Errorf("ruddervirt-setup does not offer a downgrade from %s to %s. If you must downgrade, contact selfhosted@ruddervirt.com", current, target)
	}
	return nil
}

// stabilizerPinKind separates a plain image tag value from a full image
// reference. The check "is this a release pin that is not necessary" is
// different for each. It is a port of pinKind.
type stabilizerPinKind int

const (
	stabilizerPinTag stabilizerPinKind = iota
	stabilizerPinImageRef
)

// stabilizerImagePins is an exact port of imagePins. It lists each chart
// value that pins an image. On a released chart, these pins are not
// necessary. The upstream doc comment of imagePins explains why install.sh
// wrote them in the past.
var stabilizerImagePins = []struct {
	path []string
	kind stabilizerPinKind
}{
	{[]string{"image", "tag"}, stabilizerPinTag},
	{[]string{"vncAuthProxy", "image", "tag"}, stabilizerPinTag},
	{[]string{"aileron", "image", "tag"}, stabilizerPinTag},
	{[]string{"aileron", "vncGateway", "image", "tag"}, stabilizerPinTag},
	{[]string{"aileron", "vncGateway", "bridgeImage", "tag"}, stabilizerPinTag},
	{[]string{"aileron", "grading", "graderImage"}, stabilizerPinImageRef},
	{[]string{"aileron", "aileronUI", "image", "tag"}, stabilizerPinTag},
}

// stabilizerIsReleasePin reports whether a pinned value only repeats the
// version that the chart resolves by itself. It is a port of isReleasePin.
func stabilizerIsReleasePin(kind stabilizerPinKind, value, currentVersion string) bool {
	if currentVersion == "" {
		return false
	}
	switch kind {
	case stabilizerPinTag:
		return value == currentVersion || value == "v"+currentVersion
	case stabilizerPinImageRef:
		return strings.HasSuffix(value, ":"+currentVersion) || strings.HasSuffix(value, ":v"+currentVersion)
	}
	return false
}

func lookupStabilizerPinPath(m map[string]any, path []string) (any, bool) {
	cur := any(m)
	for _, key := range path {
		asMap, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = asMap[key]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// classifyStabilizerImagePins is a port of classifyPins, with clearDevPins
// always false (see the header comment of this file). For each chart value
// that pins an image, it decides between two cases. A release pin that is
// not necessary is masked with no message. A developer override stops the
// change.
//
// The difference is important. If the code masks a developer pin with no
// message, the chart and all other images move, but that one image stays.
// Nobody sees this half upgrade until something breaks in an unexpected way.
func classifyStabilizerImagePins(effective map[string]any, currentVersion string) ([]string, error) {
	var cleared []string
	for _, pin := range stabilizerImagePins {
		raw, found := lookupStabilizerPinPath(effective, pin.path)
		if !found {
			continue
		}
		value, ok := raw.(string)
		if !ok || value == "" {
			continue
		}
		dotted := strings.Join(pin.path, ".")
		if stabilizerIsReleasePin(pin.kind, value, currentVersion) {
			cleared = append(cleared, dotted)
			continue
		}
		return nil, fmt.Errorf("%s is pinned to %q, but the release tag is %s. A version change moves all other images and leaves this image on the old tag. Remove the pin with install.sh on the host, or contact selfhosted@ruddervirt.com",
			dotted, value, currentVersion)
	}
	return cleared, nil
}

// StabilizerVersionPickerOptions changes the result of fetchAileronVersions
// (the GitHub release tags of ruddervirt/aileron, with a "v" prefix, newest
// first) into the picker options of the Update screen for the guarded
// stabilizer chart-version change.
//
// The CI of that project keeps the Aileron release tags and the stabilizer
// chart version exactly the same. The stabilizer chart includes aileron as a
// subchart pinned to the matching version, and both repositories release
// together. Thus the Aileron release list is exactly the set of valid
// stabilizer spec.version targets, and there is no separate stabilizer
// release list to fetch.
//
// The list keeps only versions at or above the currently declared version,
// so it never offers a downgrade, like the options functions of versions.k3s
// and versions.aileron. It shows the versions with a "v" prefix, like each
// other version list in this application. The code removes the "v" only when
// it makes the patch (PlanStabilizerVersionUpgrade takes the value without
// the "v").
func StabilizerVersionPickerOptions(aileronTags []string, currentVersion string) []string {
	var out []string
	for _, tag := range aileronTags {
		bare := strings.TrimPrefix(tag, "v")
		if currentVersion != "" {
			cur, curOK := parseStabilizerChartVersion(currentVersion)
			v, vOK := parseStabilizerChartVersion(bare)
			if curOK && vOK && compareStabilizerChartVersion(v, cur) < 0 {
				continue
			}
		}
		out = append(out, tag)
	}
	return out
}

// preflightStabilizerVersionUpgrade is a port of the parts of preflight that
// this tool on the host can check without a live NATS call. Self-upgrade
// must be on for this cluster. No release operation can already be running.
// The release must not come from a local spec.chartContent. If the running
// agent declares an allowedChart, the chart of the release must match it.
func preflightStabilizerVersionUpgrade(state *settings.StabilizerSettingsState) error {
	if !state.SelfUpgradeEnabled {
		return fmt.Errorf("self-upgrade is off on this cluster (chart value selfUpgrade.enabled). Contact selfhosted@ruddervirt.com")
	}
	if state.JobActive {
		return fmt.Errorf("a stabilizer release operation is already running (job helm-install-%s). Wait until it finishes, then try again", state.HelmChartName)
	}
	if state.HasLocalChartContent {
		return fmt.Errorf("this release uses a local chart (spec.chartContent). ruddervirt-setup cannot change its version")
	}
	if state.AllowedChart != "" && state.DeclaredChart != "" && state.DeclaredChart != state.AllowedChart {
		return fmt.Errorf("refusing to modify a release whose chart is %q (expected %q)", state.DeclaredChart, state.AllowedChart)
	}
	return nil
}

// PlanStabilizerVersionUpgrade validates a requested chart-version change
// from start to end: the preflight, the shape of the target version, the
// version-transition checks, and the image-pin classification. It returns
// the merge patch to apply. It works like HandleUpgrade, but it stops before
// the cluster write and before the step that records the change before the
// patch. The caller does the write with kubectl (stabilizer_version_tui.go),
// and the host has no ZoneReporter to record to.
func PlanStabilizerVersionUpgrade(state *settings.StabilizerSettingsState, targetVersion string) (patch []byte, clearedPins []string, err error) {
	if err := preflightStabilizerVersionUpgrade(state); err != nil {
		return nil, nil, err
	}
	if err := validateStabilizerTargetVersion(targetVersion); err != nil {
		return nil, nil, err
	}
	if err := checkStabilizerVersionTransition(state.DeclaredVersion, targetVersion, false, state.AllowDowngrade); err != nil {
		return nil, nil, err
	}

	cleared, err := classifyStabilizerImagePins(state.DeclaredValues, state.DeclaredVersion)
	if err != nil {
		return nil, nil, err
	}
	if state.DeclaredVersion == targetVersion && len(cleared) == 0 {
		return nil, nil, fmt.Errorf("already at %s with nothing else to change", targetVersion)
	}

	values := map[string]any{}
	for _, dotted := range cleared {
		// Mask with "", never delete. A merge-patch null on spec.values only
		// shows the copy in spec.valuesContent, which has a lower
		// precedence. See the doc comment of buildUpgradePatch
		// (internal/handler/upgrade.go) for the full reason.
		settings.SetByPath(values, dotted, "")
	}
	spec := map[string]any{"version": targetVersion}
	if len(values) > 0 {
		spec["values"] = values
	}
	patchJSON, err := json.Marshal(map[string]any{"spec": spec})
	if err != nil {
		return nil, nil, fmt.Errorf("marshal version-upgrade patch: %w", err)
	}
	return patchJSON, cleared, nil
}
