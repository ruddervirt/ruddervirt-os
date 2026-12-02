// SPDX-License-Identifier: GPL-3.0-only

// Package versions parses and compares strict vMAJOR.MINOR.PATCH tags. It
// also loads supported-versions.yaml. For KubeVirt, CDI, kube-ovn, and
// Multus (and their CRD charts), that file is a copy of the version lists of the stabilizer catalog
// (internal/components), and a test makes sure that the two agree. Those
// versions are chart versions, so use components.ParseVersion for them, not
// ParseSemver.
package versions

import (
	_ "embed"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed supported-versions.yaml
var supportedVersionsYAML []byte

// supportedVersionsFile is the shape of supported-versions.yaml.
type supportedVersionsFile struct {
	KubeVirt    []string `yaml:"kubevirt"`
	CDI         []string `yaml:"cdi"`
	KubeOVNCRDs []string `yaml:"kubeovn_crds"`
	KubeOVN     []string `yaml:"kubeovn"`
	MultusCRD   []string `yaml:"multus_crd"`
	Multus      []string `yaml:"multus"`
}

// SupportedVersions is parsed once at startup from the embedded
// supported-versions.yaml. The file lists only the versions that Rudder Virt
// tested, so maintainers edit it by hand. The k3s picker is different: it
// downloads the release tags from GitHub. Add a version to the file only
// after it passes the tests, not when it is released upstream.
var SupportedVersions supportedVersionsFile

func init() {
	// The file is compiled in, so a parse failure is a build bug. Panic so
	// that the version pickers are not empty.
	if err := yaml.Unmarshal(supportedVersionsYAML, &SupportedVersions); err != nil {
		panic(fmt.Sprintf("ruddervirt-setup/internal/versions/supported-versions.yaml failed to parse: %v", err))
	}
}

var semverPattern = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)

type parsedSemver struct {
	major, minor, patch int
}

// ParseSemver accepts a strict vMAJOR.MINOR.PATCH tag. Whitespace before or
// after the tag is allowed. A tag with a -rc, -alpha, -beta, or +build
// suffix, or with any other shape, does not parse. ParseK3sVersion and
// CompareK3sVersions in internal/k3s are separate. They accept the k3s
// `+k3sBUILD` suffix and sort an -rcN tag before its release.
func ParseSemver(v string) (parsedSemver, bool) {
	m := semverPattern.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return parsedSemver{}, false
	}
	p := parsedSemver{}
	p.major, _ = strconv.Atoi(m[1])
	p.minor, _ = strconv.Atoi(m[2])
	p.patch, _ = strconv.Atoi(m[3])
	return p, true
}

// CompareSemver returns a positive number if a > b, 0 if a == b, and a
// negative number if a < b. ok is false if a or b is not a strict
// vMAJOR.MINOR.PATCH tag.
func CompareSemver(a, b string) (int, bool) {
	pa, ok := ParseSemver(a)
	if !ok {
		return 0, false
	}
	pb, ok := ParseSemver(b)
	if !ok {
		return 0, false
	}
	if pa.major != pb.major {
		return pa.major - pb.major, true
	}
	if pa.minor != pb.minor {
		return pa.minor - pb.minor, true
	}
	return pa.patch - pb.patch, true
}

// NewerVersion returns the newer of the strict-semver tags a and b. An empty
// string means "unknown", so the other tag wins. If a tag does not parse,
// NewerVersion returns a.
//
// Two places use it to merge the configured version with the version that
// runs on the cluster. These are the lowest version in the Update screen
// picker and the version saved in the configuration of this node. The
// install steps do not use it. They apply the configured version, and they
// fail if it differs from the cluster version in a way that the operator did
// not see (see clusterVersionConflict in package main).
//
// The result is never lower than either input. This makes the merge safe on
// a multi-node cluster. It can raise an old configured version to the
// version that the cluster runs. It cannot lower a version that the operator
// selected, because the picker starts at the cluster version. Without this
// rule, a node with an old configuration can apply its older version again
// after another node upgraded the cluster. That downgrades the cluster.
func NewerVersion(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	if cmp, ok := CompareSemver(b, a); ok && cmp > 0 {
		return b
	}
	return a
}
