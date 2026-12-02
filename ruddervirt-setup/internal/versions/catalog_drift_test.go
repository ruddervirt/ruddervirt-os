// SPDX-License-Identifier: GPL-3.0-only

package versions

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"testing"

	"ruddervirt-setup/internal/components"
)

// TestSupportedVersionsMatchTheCatalog fails when supported-versions.yaml or
// default-versions.yaml drift from the vendored stabilizer catalog
// (internal/components/stabilizer-components.json).
func TestSupportedVersionsMatchTheCatalog(t *testing.T) {
	lists := map[string][]string{
		components.KubeVirt:    SupportedVersions.KubeVirt,
		components.CDI:         SupportedVersions.CDI,
		components.KubeOVNCRDs: SupportedVersions.KubeOVNCRDs,
		components.KubeOVN:     SupportedVersions.KubeOVN,
		components.MultusCRD:   SupportedVersions.MultusCRD,
		components.Multus:      SupportedVersions.Multus,
	}
	for key, got := range lists {
		if want := components.MustGet(key).VersionStrings(); !reflect.DeepEqual(got, want) {
			t.Errorf("supported-versions.yaml %s = %v, want the catalog list %v", key, got, want)
		}
	}

	defaults := map[string]string{
		components.KubeVirt: DefaultKubeVirtVersion,
		components.CDI:      DefaultCDIVersion,
		components.KubeOVN:  DefaultKubeOVNVersion,
		components.Multus:   DefaultMultusVersion,
	}
	for key, got := range defaults {
		if want := components.MustGet(key).Target; got != want {
			t.Errorf("default-versions.yaml %s = %q, want the catalog target %q", key, got, want)
		}
	}
}

// TestHelmChartTemplatesMatchTheCatalog fails when a HelmChart template of
// a component names another chart or repo than the catalog, or has no
// failurePolicy: abort. Stabilizer refuses to upgrade such a HelmChart.
func TestHelmChartTemplatesMatchTheCatalog(t *testing.T) {
	templates := map[string]string{
		components.KubeVirt:    "kubevirt-helmchart.yaml",
		components.CDI:         "cdi-helmchart.yaml",
		components.KubeOVNCRDs: "kube-ovn-crds-helmchart.yaml",
		components.KubeOVN:     "kube-ovn.yaml",
		components.MultusCRD:   "multus-crd-helmchart.yaml",
		components.Multus:      "multus.yaml",
	}
	field := func(s, name string) string {
		m := regexp.MustCompile(`(?m)^  ` + name + `: (\S+)$`).FindStringSubmatch(s)
		if m == nil {
			return ""
		}
		return m[1]
	}
	for key, file := range templates {
		data, err := os.ReadFile("../manifests/manifests/" + file)
		if err != nil {
			t.Fatal(err)
		}
		s := string(data)
		c := components.MustGet(key)
		if got := field(s, "name"); got != c.HelmChart {
			t.Errorf("%s: metadata.name %q, want %q", file, got, c.HelmChart)
		}
		if got := field(s, "chart"); got != c.Chart {
			t.Errorf("%s: spec.chart %q, want %q", file, got, c.Chart)
		}
		if got := field(s, "repo"); got != c.Repo {
			t.Errorf("%s: spec.repo %q, want %q", file, got, c.Repo)
		}
		if got := field(s, "failurePolicy"); got != "abort" {
			t.Errorf("%s: failurePolicy %q, want abort", file, got)
		}
	}
}

// TestVendoredCatalogMatchesStabilizer compares the vendored copy with the
// "components" block of generated/commands.json in a stabilizer checkout.
// ruddervirt/stabilizer is private, so the build cannot fetch it. Set
// STABILIZER_COMMANDS_JSON to the path of that file to run this check, for
// example after a change of the pinned stabilizer version.
func TestVendoredCatalogMatchesStabilizer(t *testing.T) {
	path := os.Getenv("STABILIZER_COMMANDS_JSON")
	if path == "" {
		t.Skip("STABILIZER_COMMANDS_JSON is not set")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var upstream struct {
		Components any `json:"components"`
	}
	if err := json.Unmarshal(data, &upstream); err != nil {
		t.Fatal(err)
	}
	vendoredData, err := os.ReadFile("../components/stabilizer-components.json")
	if err != nil {
		t.Fatal(err)
	}
	var vendored any
	if err := json.Unmarshal(vendoredData, &vendored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(upstream.Components, vendored) {
		t.Error("internal/components/stabilizer-components.json differs from the components block of " + path + ". Copy it again")
	}
}

// TestStabilizerPinIsNotOlderThanTheCatalog fails when the stabilizer
// release that new installs get is older than the release that the vendored
// catalog came from (internal/components/stabilizer-components.version).
// Such a box would run a stabilizer that does not know some components or
// versions that ruddervirt-setup installs.
func TestStabilizerPinIsNotOlderThanTheCatalog(t *testing.T) {
	cmp, ok := CompareSemver(DefaultStabilizerVersion, components.CatalogSource())
	if !ok {
		t.Fatalf("cannot compare stabilizer pin %q with catalog source %q", DefaultStabilizerVersion, components.CatalogSource())
	}
	if cmp < 0 {
		t.Errorf("default-versions.yaml pins stabilizer %s, older than %s, the release that stabilizer-components.json came from",
			DefaultStabilizerVersion, components.CatalogSource())
	}
}
