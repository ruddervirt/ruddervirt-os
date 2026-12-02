// SPDX-License-Identifier: GPL-3.0-only

// Package components holds the catalog of the six cluster components that
// both ruddervirt-setup and stabilizer change: kubevirt, cdi, kube-ovn-crds,
// kube-ovn, multus-crd, and multus. Each one is a k3s HelmChart resource in
// kube-system.
//
// The two writers meet at that HelmChart resource, like the stabilizer
// settings. The live resource is the truth, and the last write wins. See the
// section "Two writers: the ruddervirt-os menu and stabilizer" in AGENTS.md
// of the stabilizer repository. To stay compatible, ruddervirt-setup follows
// these rules:
//
//   - The allowed versions come from this catalog, not from code.
//   - A HelmChart that exists gets a patch of spec.version only, after the
//     guards in PlanVersionPatch. The patch first tests that spec.version is
//     still the version that the guards read, so a change by stabilizer in
//     between makes the API server refuse it. ruddervirt-setup never applies
//     the full manifest over it, and never rewrites its valuesContent.
//   - A missing HelmChart is created with kubectl create, never with apply.
//     If stabilizer created it in between, the create fails, and the
//     existing object wins.
//   - The configured version of a component is the live spec.version.
//
// stabilizer-components.json is a copy of the "components" block of
// generated/commands.json in the stabilizer repository. Maintainers update
// the copy by hand, like internal/stabilizer/settings/stabilizer-settings.yaml.
// ruddervirt/stabilizer is a private repository, so the build cannot download
// it. Update the copy each time that the pinned stabilizer version changes,
// and update internal/versions/supported-versions.yaml and
// default-versions.yaml to match. A test fails when they do not agree.
// stabilizer-components.version names the stabilizer release that the copy
// came from. A test fails when the pinned stabilizer is older than it.
package components

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

//go:embed stabilizer-components.json
var catalogJSON []byte

//go:embed stabilizer-components.version
var catalogSourceVersion string

// CatalogSource returns the stabilizer release that
// stabilizer-components.json was copied from, for example "v0.0.74".
func CatalogSource() string { return strings.TrimSpace(catalogSourceVersion) }

// Keys of the components in the catalog.
const (
	KubeVirt    = "kubevirt"
	CDI         = "cdi"
	KubeOVNCRDs = "kube-ovn-crds"
	KubeOVN     = "kube-ovn"
	MultusCRD   = "multus-crd"
	Multus      = "multus"
)

// AwaitingAdoptionMessage is the text that the install step and the Update
// screen show for a KubeVirt or CDI that an older ruddervirt-setup installed
// with kubectl apply. Such an install has no HelmChart. ruddervirt-setup
// does not upgrade it, because stabilizer adopts it into a HelmChart first.
const AwaitingAdoptionMessage = "waiting for stabilizer adoption"

// MaxVersionLen is a copy of MaxVersionLen in internal/components of
// stabilizer. A longer string is refused before it is parsed.
const MaxVersionLen = 32

// versionRE is a copy of versionRE in internal/components/components.go of
// stabilizer. A version has an optional leading "v", and either the "+fix.N"
// suffix of the ruddervirt charts or the "+vN.N" build suffix of the rke2
// charts. Leading zeros are allowed, because rke2-multus publishes v4.3.017.
var versionRE = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)\.([0-9]+)(?:\+fix\.([0-9]+)|(\+v[0-9]+\.[0-9]+))?$`)

// Version is a parsed chart version.
type Version struct {
	Major, Minor, Patch, Fix int
	// Build is an rke2 build suffix such as "+v1.3436", kept as it is.
	// Compare and SameRelease ignore it. It marks another packaging of the
	// same chart: rke2-multus "4.3.204+v1.3436" also renders the
	// NetworkAttachmentDefinition CRD, and "4.3.204" does not.
	Build string
}

// ParseVersion parses a chart version such as "1.9.1", "1.9.1+fix.2",
// "v4.3.017", or "4.3.204+v1.3436". It is a port of ParseVersion in
// stabilizer. Use it, not versions.ParseSemver, for these components.
func ParseVersion(s string) (Version, bool) {
	if len(s) > MaxVersionLen {
		return Version{}, false
	}
	m := versionRE.FindStringSubmatch(s)
	if m == nil {
		return Version{}, false
	}
	var out [4]int
	for i := range 4 {
		if m[i+1] == "" {
			continue
		}
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return Version{}, false
		}
		out[i] = n
	}
	return Version{Major: out[0], Minor: out[1], Patch: out[2], Fix: out[3], Build: m[5]}, true
}

// Compare returns -1, 0, or 1. A "+fix.N" build sorts after its base
// version. A build suffix ("+v1.3436") compares equal to the plain version.
func (v Version) Compare(o Version) int {
	for _, d := range [][2]int{{v.Major, o.Major}, {v.Minor, o.Minor}, {v.Patch, o.Patch}, {v.Fix, o.Fix}} {
		switch {
		case d[0] > d[1]:
			return 1
		case d[0] < d[1]:
			return -1
		}
	}
	return 0
}

// SameRelease reports whether two versions name the same upstream release,
// and ignores a "+fix.N" chart rebuild.
func (v Version) SameRelease(o Version) bool {
	return v.Major == o.Major && v.Minor == o.Minor && v.Patch == o.Patch
}

// CompareVersions parses and compares a and b. ok is false when either does
// not parse.
func CompareVersions(a, b string) (int, bool) {
	va, ok := ParseVersion(a)
	if !ok {
		return 0, false
	}
	vb, ok := ParseVersion(b)
	if !ok {
		return 0, false
	}
	return va.Compare(vb), true
}

// AtLeastRelease reports whether version names the same release as want or
// a newer one. It ignores the "v" prefix and "+fix.N". It is false when
// either does not parse. It is a port of AtLeastRelease in stabilizer.
func AtLeastRelease(version, want string) bool {
	v, ok := ParseVersion(version)
	if !ok {
		return false
	}
	w, ok := ParseVersion(want)
	if !ok {
		return false
	}
	v.Fix, w.Fix = 0, 0
	return v.Compare(w) >= 0
}

// ListedVersion is one version in the catalog.
type ListedVersion struct {
	Version         string `json:"version"`
	MinFrom         string `json:"min_from,omitempty"`
	FollowsImageTag bool   `json:"follows_image_tag,omitempty"`
}

// Adopt is present for a component that stabilizer can adopt from a
// kubectl-applied install.
type Adopt struct {
	TargetNamespace    string `json:"target_namespace"`
	OperatorDeployment string `json:"operator_deployment,omitempty"`
	VersionOf          string `json:"version_of,omitempty"`
	After              string `json:"after,omitempty"`
}

// Component is one entry of the catalog. Only the fields that
// ruddervirt-setup uses are decoded.
type Component struct {
	Key          string          `json:"key"`
	HelmChart    string          `json:"helmchart"`
	Chart        string          `json:"chart"`
	Repo         string          `json:"repo,omitempty"`
	Target       string          `json:"target"`
	Versions     []ListedVersion `json:"versions"`
	MaxMinorStep int             `json:"max_minor_step"`
	Adopt        *Adopt          `json:"adopt,omitempty"`
	CRDsFrom     string          `json:"crds_from,omitempty"`
	Summary      string          `json:"summary"`
}

type catalog struct {
	HelmChartNamespace string      `json:"helmchart_namespace"`
	Components         []Component `json:"components"`
}

var parsed catalog

func init() {
	// The file is compiled in, so a parse failure is a build bug.
	if err := json.Unmarshal(catalogJSON, &parsed); err != nil {
		panic(fmt.Sprintf("ruddervirt-setup/internal/components/stabilizer-components.json failed to parse: %v", err))
	}
	for _, c := range parsed.Components {
		for _, v := range c.Versions {
			if _, ok := ParseVersion(v.Version); !ok {
				panic(fmt.Sprintf("stabilizer-components.json: %s version %q does not parse", c.Key, v.Version))
			}
		}
	}
}

// HelmChartNamespace is the namespace of every component HelmChart.
func HelmChartNamespace() string { return parsed.HelmChartNamespace }

// All returns the catalog in its order (kube-ovn-crds before kube-ovn).
func All() []Component {
	return append([]Component(nil), parsed.Components...)
}

// Get returns the component with key.
func Get(key string) (Component, bool) {
	for _, c := range parsed.Components {
		if c.Key == key {
			return c, true
		}
	}
	return Component{}, false
}

// MustGet returns the component with key, and panics if it is not in the
// catalog. Use it only with the constants above: the drift test makes sure
// that each of them exists.
func MustGet(key string) Component {
	c, ok := Get(key)
	if !ok {
		panic(fmt.Sprintf("component %q is not in stabilizer-components.json", key))
	}
	return c
}

// JobName is the helm-controller install Job of the component.
func (c Component) JobName() string { return "helm-install-" + c.HelmChart }

// TargetNamespace is the namespace of the helm release of the component,
// which holds its release Secrets. The catalog names it only for a
// component that stabilizer adopts. kube-ovn and multus install into the
// HelmChart namespace.
func (c Component) TargetNamespace() string {
	if c.Adopt != nil && c.Adopt.TargetNamespace != "" {
		return c.Adopt.TargetNamespace
	}
	return HelmChartNamespace()
}

// FailedReleaseError is the error for a component whose release failed
// under failurePolicy abort (see InstallStuckAfter).
func (c Component) FailedReleaseError() error {
	return fmt.Errorf("%s", FailedReleaseMessage(c.HelmChart, c.TargetNamespace()))
}

// VersionStrings returns the listed versions, oldest first.
func (c Component) VersionStrings() []string {
	out := make([]string, len(c.Versions))
	for i, v := range c.Versions {
		out[i] = v.Version
	}
	return out
}

// Listed returns the entry for an exact version string.
func (c Component) Listed(version string) (ListedVersion, bool) {
	for _, v := range c.Versions {
		if v.Version == version {
			return v, true
		}
	}
	return ListedVersion{}, false
}

// Canonical returns the listed version string that version names. An exact
// match wins. Otherwise a listed version that compares equal matches, so a
// configuration from an older ruddervirt-setup ("v1.9.1") maps to the chart
// version "1.9.1". A version with a build suffix ("+v1.3436") never matches:
// ruddervirt-setup never installs the "+v" packaging of rke2-multus.
func (c Component) Canonical(version string) (string, bool) {
	if _, ok := c.Listed(version); ok {
		return version, true
	}
	v, ok := ParseVersion(version)
	if !ok || v.Build != "" {
		return "", false
	}
	for _, l := range c.Versions {
		lv, _ := ParseVersion(l.Version)
		if lv.Compare(v) == 0 && lv.Build == "" {
			return l.Version, true
		}
	}
	return "", false
}

// NewerListed returns the listed versions that are newer than current,
// newest first. If current does not parse (no live version, or a version
// that ruddervirt-setup does not understand), it returns every listed
// version. A listed version that compares equal to current but is not the
// same string is included: it moves a box off the "+v" packaging of
// rke2-multus.
func (c Component) NewerListed(current string) []string {
	cur, ok := ParseVersion(current)
	var out []string
	for i := len(c.Versions) - 1; i >= 0; i-- {
		s := c.Versions[i].Version
		if ok {
			v, _ := ParseVersion(s)
			cmp := v.Compare(cur)
			if cmp < 0 || (cmp == 0 && s == current) {
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

// CheckTransition reports why current may not move to target in one step,
// or nil if it may. It is a port of CheckTransition in stabilizer: target
// must be listed, current must parse, no downgrade, no major change, at most
// MaxMinorStep minor versions, and min_from when it is set.
func (c Component) CheckTransition(current, target string) error {
	entry, ok := c.Listed(target)
	if !ok {
		return fmt.Errorf("%s %q is not a listed version; listed: %v", c.Key, target, c.VersionStrings())
	}
	cur, ok := ParseVersion(current)
	if !ok {
		return fmt.Errorf("the %s HelmChart is at %q, which is not a chart version that ruddervirt-setup understands. Change it on the box", c.Key, current)
	}
	tgt, _ := ParseVersion(target)
	switch cmp := tgt.Compare(cur); {
	case cmp == 0:
		return nil
	case cmp < 0:
		return fmt.Errorf("refusing to downgrade %s (%s -> %s): its operator and CRDs do not support it", c.Key, current, target)
	}
	if tgt.Major != cur.Major {
		return fmt.Errorf("refusing a cross-major change of %s (%s -> %s). Upgrade on the box", c.Key, current, target)
	}
	if step := tgt.Minor - cur.Minor; step > c.MaxMinorStep {
		return fmt.Errorf("refusing %s %s -> %s: that is %d minor versions, and at most %d per step is supported. Upgrade through the versions in between",
			c.Key, current, target, step, c.MaxMinorStep)
	}
	if entry.MinFrom != "" {
		floor, _ := ParseVersion(entry.MinFrom)
		if cur.Compare(floor) < 0 {
			return fmt.Errorf("refusing %s %s -> %s: the CRDs changed at %s and helm does not apply them. Upgrade on the box",
				c.Key, current, target, entry.MinFrom)
		}
	}
	return nil
}
