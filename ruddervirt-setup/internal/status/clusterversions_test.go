// SPDX-License-Identifier: GPL-3.0-only

package status

import (
	"reflect"
	"testing"

	"ruddervirt-setup/internal/exec/exectest"
)

// TestNormalizeVersionTag: the HelmChart components store their tag in two
// shapes. kube-ovn and multus get the configured value with no change
// ("v1.15.32"). Aileron has plain semver, because a Helm chart version must
// be plain semver ("0.0.55"). Both must compare correctly with a configured
// version. If not, a cluster that runs exactly the configured version shows
// a difference, and an apply that is not necessary runs.
func TestNormalizeVersionTag(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"already prefixed", "v1.15.32", "v1.15.32"},
		{"bare semver gets its v back", "0.0.55", "v0.0.55"},
		{"trailing newline from jsonpath", "v1.9.1\n", "v1.9.1"},
		{"surrounding whitespace", "  1.65.0  ", "v1.65.0"},
		{"empty stays empty - unknown, not a version", "", ""},
		{"whitespace only stays empty", "   \n", ""},
	}
	for _, c := range cases {
		if got := normalizeVersionTag(c.raw); got != c.want {
			t.Errorf("%s: normalizeVersionTag(%q) = %q, want %q", c.name, c.raw, got, c.want)
		}
	}
}

// TestFetchClusterComponentVersionsIsUnreachableWithoutK3s: K3sServiceActive
// exists because of the ENOEXEC problem. Before k3s is installed, each
// kubectl call can falsely exit with 0. Thus, on a host with no k3s service,
// the probe must not report Reachable. It must not show five empty versions
// as fact.
func TestFetchClusterComponentVersionsIsUnreachableWithoutK3s(t *testing.T) {
	if K3sServiceActive() {
		t.Skip("k3s is running on this host - the no-k3s branch isn't reachable")
	}
	got := FetchClusterComponentVersions("/usr/local/bin/kubectl")
	if got.Reachable {
		t.Error("FetchClusterComponentVersions().Reachable = true with k3s.service inactive")
	}
	if !reflect.DeepEqual(got, ClusterComponentVersions{}) {
		t.Errorf("FetchClusterComponentVersions() = %+v, want the zero value", got)
	}
}

// TestFetchClusterComponentVersionsReadsLiveHelmCharts: the component
// versions are the live HelmChart spec.version, as it is. A KubeVirt with no
// HelmChart but a running operator is a kubectl-applied install that waits
// for stabilizer adoption.
func TestFetchClusterComponentVersionsReadsLiveHelmCharts(t *testing.T) {
	r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		switch {
		case exectest.CmdContains(name, args, "get", "helmchart.helm.cattle.io", "kube-ovn"):
			return exectest.Outcome{Out: []byte("v1.15.32\tabort")}
		case exectest.CmdContains(name, args, "get", "helmchart.helm.cattle.io", "multus"):
			// A multus HelmChart from an older ruddervirt-setup: no
			// failurePolicy.
			return exectest.Outcome{Out: []byte("4.3.204+v1.3436\t\n")}
		case exectest.CmdContains(name, args, "get", "helmchart.helm.cattle.io", "kubevirt"):
			return exectest.Outcome{Err: exectest.ErrFake}
		case exectest.CmdContains(name, args, "get", "helmchart.helm.cattle.io", "cdi"):
			return exectest.Outcome{Out: []byte("1.65.0\tabort")}
		case exectest.CmdContains(name, args, "get", "kubevirt", "kubevirt"):
			return exectest.Outcome{Out: []byte("v1.9.1")}
		case exectest.CmdContains(name, args, "get", "helmchart.helm.cattle.io", "aileron"):
			return exectest.Outcome{Out: []byte("0.0.63")}
		}
		return exectest.Outcome{}
	}}
	var got ClusterComponentVersions
	exectest.WithFakeRunner(r, func() { got = FetchClusterComponentVersions("/usr/local/bin/kubectl") })
	want := ClusterComponentVersions{
		Reachable: true, KubeOVN: "v1.15.32", Multus: "4.3.204+v1.3436", KubeVirt: "v1.9.1", CDI: "1.65.0", Aileron: "v0.0.63",
		KubeVirtAwaitingAdoption: true,
		NotAbort:                 map[string]string{"multus": ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("FetchClusterComponentVersions() = %+v, want %+v", got, want)
	}
}
