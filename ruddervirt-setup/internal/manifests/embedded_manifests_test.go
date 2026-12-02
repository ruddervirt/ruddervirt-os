// SPDX-License-Identifier: GPL-3.0-only

package manifests

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/exec/exectest"
)

// testMsg, testWrap, and drainTestStrings replace the exec.StepMsg type, the
// wrapper, and the drain helper of package main.
type testMsg string

func testWrap(line string) exec.StepMsg { return testMsg(line) }

func drainTestStrings(ch chan exec.StepMsg) []string {
	var out []string
	for {
		select {
		case msg := <-ch:
			if s, ok := msg.(testMsg); ok {
				out = append(out, string(s))
			}
		default:
			return out
		}
	}
}

// testWritePrivileged copies the behavior of internal/config.WritePrivileged
// (a temporary file, then a privileged mkdir -p and mv). Thus the tests see
// the same "mv" command shape.
func testWritePrivileged(path string, data []byte) error {
	tmp, err := os.CreateTemp("", "ruddervirt-setup-manifests-test-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0644); err != nil {
		return err
	}
	if out, err := exec.RunPrivileged("/usr/bin/mkdir", "-p", filepath.Dir(path)).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	if out, err := exec.RunPrivileged("/usr/bin/mv", tmpPath, path).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	return nil
}

func TestWriteStorageManifests(t *testing.T) {
	t.Run("rook-ceph writes its HelmChart files to /etc/ruddervirt/manifests in order", func(t *testing.T) {
		r := &exectest.FakeRunner{}
		ch := make(chan exec.StepMsg, 100)
		var paths []string
		var err error
		exectest.WithFakeRunner(r, func() { paths, err = WriteStorageManifests(ch, testWrap, testWritePrivileged, "rook-ceph") })
		if err != nil {
			t.Fatalf("WriteStorageManifests(rook-ceph) err = %v, want nil", err)
		}
		want := []string{
			"/etc/ruddervirt/manifests/rook-ceph-operator-helmchart.yaml",
			"/etc/ruddervirt/manifests/rook-ceph-cluster-helmchart.yaml",
		}
		if strings.Join(paths, " ") != strings.Join(want, " ") {
			t.Errorf("WriteStorageManifests(rook-ceph) paths = %v, want %v", paths, want)
		}
		for _, dest := range want {
			found := false
			for _, c := range r.Calls {
				if exectest.CmdContains("", strings.Fields(c), "mv", dest) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("no privileged mv to %q among calls %v", dest, r.Calls)
			}
		}
	})

	t.Run("unknown engine errors without touching the runner or ch", func(t *testing.T) {
		r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
			t.Errorf("unexpected command for unknown engine: %s %v", name, args)
			return exectest.Outcome{}
		}}
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() { _, err = WriteStorageManifests(ch, testWrap, testWritePrivileged, "made-up-engine") })
		if err == nil {
			t.Fatal("WriteStorageManifests(made-up-engine) err = nil, want an error")
		}
		if len(drainTestStrings(ch)) != 0 {
			t.Error("expected no ch messages for an unknown engine")
		}
	})
}

func TestWriteManifestFile(t *testing.T) {
	t.Run("writes the embedded file to /etc/ruddervirt/manifests", func(t *testing.T) {
		r := &exectest.FakeRunner{}
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() { err = WriteManifestFile(ch, testWrap, testWritePrivileged, "kube-ovn.yaml") })
		if err != nil {
			t.Fatalf("WriteManifestFile(kube-ovn.yaml) err = %v, want nil", err)
		}
		const dest = "/etc/ruddervirt/manifests/kube-ovn.yaml"
		found := false
		for _, c := range r.Calls {
			if exectest.CmdContains("", strings.Fields(c), "mv", dest) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("no privileged mv to %q among calls %v", dest, r.Calls)
		}
	})

	t.Run("unknown file errors without touching the runner", func(t *testing.T) {
		r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
			t.Errorf("unexpected command for unknown file: %s %v", name, args)
			return exectest.Outcome{}
		}}
		ch := make(chan exec.StepMsg, 100)
		var err error
		exectest.WithFakeRunner(r, func() { err = WriteManifestFile(ch, testWrap, testWritePrivileged, "made-up.yaml") })
		if err == nil {
			t.Fatal("WriteManifestFile(made-up.yaml) err = nil, want an error")
		}
	})
}

// TestManifestVersionPlaceholders finds a manual YAML edit error, for
// example a wrong placeholder name. Without the test, spec.version stays a
// literal string and not a real chart version, and helm-controller cannot
// resolve it.
func TestManifestVersionPlaceholders(t *testing.T) {
	cases := []struct {
		file        string
		placeholder string
	}{
		{"kube-ovn.yaml", "__KUBE_OVN_VERSION__"},
		{"multus.yaml", "__MULTUS_VERSION__"},
	}
	for _, c := range cases {
		data, err := manifestsFS.ReadFile("manifests/" + c.file)
		if err != nil {
			t.Fatalf("reading manifests/%s: %v", c.file, err)
		}
		if !strings.Contains(string(data), c.placeholder) {
			t.Errorf("manifests/%s doesn't contain %s", c.file, c.placeholder)
		}
	}
}

// TestStabilizerHelmChartPlaceholders tests the valuesContent of the
// stabilizer HelmChart. Each placeholder that applyStabilizer replaces must
// be there. This includes the vncAuthProxy ingress host, which the chart
// marks as `required` with no default. The install stops without it.
func TestStabilizerHelmChartPlaceholders(t *testing.T) {
	data, err := manifestsFS.ReadFile("manifests/stabilizer-helmchart.yaml")
	if err != nil {
		t.Fatalf("reading stabilizer-helmchart.yaml: %v", err)
	}
	for _, p := range []string{"__STABILIZER_VERSION__", "__STABILIZER_ZONE__", "__NATS_URL__", "__VNC_INGRESS_HOST__"} {
		if !strings.Contains(string(data), p) {
			t.Errorf("stabilizer-helmchart.yaml doesn't contain %s", p)
		}
	}
}

// TestHelmChartPlaceholders makes sure that each HelmChart template has the
// placeholders that its caller replaces.
func TestHelmChartPlaceholders(t *testing.T) {
	cases := map[string][]string{
		"kubevirt-helmchart.yaml":           {"__KUBEVIRT_VERSION__", "oci://ghcr.io/ruddervirt/charts/kubevirt", "takeOwnership: true"},
		"cdi-helmchart.yaml":                {"__CDI_VERSION__", "oci://ghcr.io/ruddervirt/charts/cdi", "takeOwnership: true"},
		"multus-crd-helmchart.yaml":         {"__MULTUS_CRD_VERSION__", "chart: rke2-multus-crd", "takeOwnership: true", "forceConflicts: true", "failurePolicy: abort"},
		"kube-ovn-config.yaml":              {"kind: HelmChartConfig", "masterNodes: [__MASTER_NODES__]"},
		"ruddervirt-storage-helmchart.yaml": {"__RELEASE_NAME__", "__CHART_CONTENT__", "__ENGINE__", "__CLASSES__", "__PROFILES__", "takeOwnership: true", "forceConflicts: true", "failurePolicy: abort"},
	}
	for file, tokens := range cases {
		data, err := manifestsFS.ReadFile("manifests/" + file)
		if err != nil {
			t.Fatalf("reading manifests/%s: %v", file, err)
		}
		for _, tok := range tokens {
			if !strings.Contains(string(data), tok) {
				t.Errorf("manifests/%s doesn't contain %s", file, tok)
			}
		}
	}
}

// TestStorageEngineManifestsExist makes sure that each file in
// StorageEngineManifests is embedded.
func TestStorageEngineManifestsExist(t *testing.T) {
	for engine, files := range StorageEngineManifests {
		for _, f := range files {
			if _, err := manifestsFS.ReadFile("manifests/" + f); err != nil {
				t.Errorf("engine %s: manifests/%s is not embedded: %v", engine, f, err)
			}
		}
	}
}

// TestEmbeddedManifestsAreHelmCharts makes sure that ruddervirt-setup gives
// only HelmChart objects to kubectl apply. A new component must come as a
// Helm chart (upstream, from ruddervirt/helmcharts, or a local chart under
// charts/), not as a raw manifest.
func TestEmbeddedManifestsAreHelmCharts(t *testing.T) {
	err := fs.WalkDir(manifestsFS, "manifests", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(p, "manifests/")
		data, err := manifestsFS.ReadFile(p)
		if err != nil {
			return err
		}
		// Replace the placeholders, so that a template parses as YAML.
		text := placeholderPattern.ReplaceAllString(string(data), "x")
		dec := yaml.NewDecoder(strings.NewReader(text))
		n := 0
		for {
			var doc struct {
				APIVersion string `yaml:"apiVersion"`
				Kind       string `yaml:"kind"`
			}
			if err := dec.Decode(&doc); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				t.Errorf("manifests/%s: %v", rel, err)
				return nil
			}
			if doc.Kind == "" {
				continue
			}
			n++
			// A HelmChartConfig only adds values to the HelmChart of the
			// same name (see kube-ovn-config.yaml), so it is allowed too.
			if (doc.Kind != "HelmChart" && doc.Kind != "HelmChartConfig") || doc.APIVersion != "helm.cattle.io/v1" {
				t.Errorf("manifests/%s has a %s %s document; only helm.cattle.io/v1 HelmChart and HelmChartConfig objects are allowed", rel, doc.APIVersion, doc.Kind)
			}
		}
		if n == 0 {
			t.Errorf("manifests/%s has no HelmChart document", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

var placeholderPattern = regexp.MustCompile(`__[A-Z_]+__`)

// TestPackageChart makes sure that the archive is the same on each call (so
// a re-apply starts no Helm upgrade) and that it has the layout that Helm
// expects.
func TestPackageChart(t *testing.T) {
	a, err := PackageChart("ruddervirt-storage")
	if err != nil {
		t.Fatalf("PackageChart() err = %v", err)
	}
	b, err := PackageChart("ruddervirt-storage")
	if err != nil {
		t.Fatalf("PackageChart() second call err = %v", err)
	}
	if a != b {
		t.Error("PackageChart() gives different bytes on two calls")
	}

	raw, err := base64.StdEncoding.DecodeString(a)
	if err != nil {
		t.Fatalf("decoding base64: %v", err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	tr := tar.NewReader(gz)
	names := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar: %v", err)
		}
		names[hdr.Name] = true
	}
	for _, want := range []string{
		"ruddervirt-storage/Chart.yaml",
		"ruddervirt-storage/values.yaml",
		"ruddervirt-storage/templates/storageclass.yaml",
		"ruddervirt-storage/templates/storageprofile.yaml",
		"ruddervirt-storage/templates/volumesnapshotclass.yaml",
	} {
		if !names[want] {
			t.Errorf("archive has no %s; entries = %v", want, names)
		}
	}

	if _, err := PackageChart("made-up"); err == nil {
		t.Error("PackageChart(made-up) err = nil, want an error")
	}
}

// TestKubeOvnConfigSetsOnlyValues: a HelmChartConfig can override
// failurePolicy, serverSideApply, and forceConflicts of its HelmChart. The
// kube-ovn HelmChartConfig must not, or it undercuts the failurePolicy:
// abort guard of stabilizer and of the ruddervirt-setup menu.
func TestKubeOvnConfigSetsOnlyValues(t *testing.T) {
	data, err := manifestsFS.ReadFile("manifests/kube-ovn-config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Metadata struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"metadata"`
		Spec map[string]any `yaml:"spec"`
	}
	if err := yaml.Unmarshal([]byte(placeholderPattern.ReplaceAllString(string(data), "x")), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Metadata.Name != "kube-ovn" || doc.Metadata.Namespace != "kube-system" {
		t.Errorf("metadata = %s/%s, want kube-system/kube-ovn (the HelmChart it adds values to)", doc.Metadata.Namespace, doc.Metadata.Name)
	}
	for k := range doc.Spec {
		if k != "valuesContent" {
			t.Errorf("kube-ovn-config.yaml sets spec.%s; only valuesContent is allowed", k)
		}
	}
}
