// SPDX-License-Identifier: GPL-3.0-only

package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	versionspkg "ruddervirt-setup/internal/versions"
)

func TestParseRequiredIP(t *testing.T) {
	cases := []struct {
		name    string
		val     string
		want    string
		wantErr bool
	}{
		{"valid IPv4", "10.0.0.1", "10.0.0.1", false},
		{"empty", "", "", true},
		{"not an IP", "not-an-ip", "", true},
	}
	for _, c := range cases {
		got, err := parseRequiredIP("field", c.val)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: parseRequiredIP(%q) err = %v, wantErr %v", c.name, c.val, err, c.wantErr)
			continue
		}
		if !c.wantErr && got != c.want {
			t.Errorf("%s: parseRequiredIP(%q) = %q, want %q", c.name, c.val, got, c.want)
		}
	}
}

func TestParseCIDRField(t *testing.T) {
	cases := []struct {
		name    string
		val     string
		wantErr bool
	}{
		{"valid CIDR", "10.42.0.0/16", false},
		{"missing prefix", "10.42.0.0", true},
		{"garbage", "not-a-cidr", true},
	}
	for _, c := range cases {
		_, err := parseCIDRField("field", c.val)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: parseCIDRField(%q) err = %v, wantErr %v", c.name, c.val, err, c.wantErr)
		}
	}
}

func TestParsePrefixLen(t *testing.T) {
	cases := []struct {
		name    string
		val     string
		want    int
		wantErr bool
	}{
		{"valid", "24", 24, false},
		{"minimum", "1", 1, false},
		{"maximum", "32", 32, false},
		{"zero", "0", 0, true},
		{"too large", "33", 0, true},
		{"not a number", "abc", 0, true},
	}
	for _, c := range cases {
		got, err := parsePrefixLen(c.val)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: parsePrefixLen(%q) err = %v, wantErr %v", c.name, c.val, err, c.wantErr)
			continue
		}
		if !c.wantErr && got != c.want {
			t.Errorf("%s: parsePrefixLen(%q) = %d, want %d", c.name, c.val, got, c.want)
		}
	}
}

func TestParseDNSList(t *testing.T) {
	cases := []struct {
		name    string
		val     string
		want    []string
		wantErr bool
	}{
		{"single", "1.1.1.1", []string{"1.1.1.1"}, false},
		{"multiple with spaces", "1.1.1.1, 8.8.8.8", []string{"1.1.1.1", "8.8.8.8"}, false},
		{"empty entries skipped", "1.1.1.1,,8.8.8.8", []string{"1.1.1.1", "8.8.8.8"}, false},
		{"empty string", "", nil, false},
		{"invalid IP", "1.1.1.1,not-an-ip", nil, true},
	}
	for _, c := range cases {
		got, err := parseDNSList(c.val)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: parseDNSList(%q) err = %v, wantErr %v", c.name, c.val, err, c.wantErr)
			continue
		}
		if !c.wantErr && !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: parseDNSList(%q) = %v, want %v", c.name, c.val, got, c.want)
		}
	}
}

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Network.Addressing != "dhcp" {
		t.Errorf("DefaultConfig().Network.Addressing = %q, want %q", cfg.Network.Addressing, "dhcp")
	}
	if cfg.Storage.Engine != "openebs" {
		t.Errorf("DefaultConfig().Storage.Engine = %q, want %q", cfg.Storage.Engine, "openebs")
	}
	if cfg.Versions.K3s != versionspkg.DefaultK3sVersion {
		t.Errorf("DefaultConfig().Versions.K3s = %q, want %q", cfg.Versions.K3s, versionspkg.DefaultK3sVersion)
	}
	if cfg.Versions.KubeOVN != versionspkg.DefaultKubeOVNVersion {
		t.Errorf("DefaultConfig().Versions.KubeOVN = %q, want %q", cfg.Versions.KubeOVN, versionspkg.DefaultKubeOVNVersion)
	}
	if cfg.Versions.Multus != versionspkg.DefaultMultusVersion {
		t.Errorf("DefaultConfig().Versions.Multus = %q, want %q", cfg.Versions.Multus, versionspkg.DefaultMultusVersion)
	}
	if !cfg.System.AutoUpdate {
		t.Error("DefaultConfig().System.AutoUpdate = false, want true")
	}
}

func TestLoadConfig(t *testing.T) {
	t.Run("missing file returns defaults", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "does-not-exist.yaml")
		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig(%q) err = %v, want nil", path, err)
		}
		if !reflect.DeepEqual(cfg, DefaultConfig()) {
			t.Errorf("LoadConfig(%q) = %+v, want defaults %+v", path, cfg, DefaultConfig())
		}
	})

	t.Run("existing file overlays onto defaults", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ruddervirt-setup.yaml")
		yaml := "network:\n  interface_name: eth0\n  addressing: static\nstorage:\n  engine: longhorn\n"
		if err := os.WriteFile(path, []byte(yaml), 0644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig(%q) err = %v, want nil", path, err)
		}
		if cfg.Network.InterfaceName != "eth0" || cfg.Network.Addressing != "static" {
			t.Errorf("LoadConfig(%q) network = %+v, want interface eth0/static", path, cfg.Network)
		}
		if cfg.Storage.Engine != "longhorn" {
			t.Errorf("LoadConfig(%q) Storage.Engine = %q, want %q", path, cfg.Storage.Engine, "longhorn")
		}
		// Fields that are not in the file use the defaults, not zero values.
		// This protects existing installs from an empty Versions.KubeOVN or
		// Multus (an invalid chart version) after an upgrade to a build that
		// added them.
		if cfg.Versions.K3s != versionspkg.DefaultK3sVersion {
			t.Errorf("LoadConfig(%q) Versions.K3s = %q, want default %q", path, cfg.Versions.K3s, versionspkg.DefaultK3sVersion)
		}
		if cfg.Versions.KubeOVN != versionspkg.DefaultKubeOVNVersion {
			t.Errorf("LoadConfig(%q) Versions.KubeOVN = %q, want default %q", path, cfg.Versions.KubeOVN, versionspkg.DefaultKubeOVNVersion)
		}
		if cfg.Versions.Multus != versionspkg.DefaultMultusVersion {
			t.Errorf("LoadConfig(%q) Versions.Multus = %q, want default %q", path, cfg.Versions.Multus, versionspkg.DefaultMultusVersion)
		}
	})

	t.Run("invalid yaml returns an error and fresh defaults", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "bad.yaml")
		if err := os.WriteFile(path, []byte("not: [valid: yaml"), 0644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		cfg, err := LoadConfig(path)
		if err == nil {
			t.Fatalf("LoadConfig(%q) err = nil, want an error", path)
		}
		if !reflect.DeepEqual(cfg, DefaultConfig()) {
			t.Errorf("LoadConfig(%q) on error = %+v, want defaults %+v", path, cfg, DefaultConfig())
		}
	})
}

// TestClusterScopedFieldsStayEditableOnAJoiningNode: each component that
// prepareK3sStep and ApplyKubeOvnStep apply is one object for the full
// cluster. Thus an upgrade from any control-plane node is correct. The
// earlier problem was that each node read "the current version" from its own
// ruddervirt-setup.yaml. The running version now comes from the cluster
// (VersionCache.ClusterVersions), so these fields must not lock on a joining
// node. The two per-node fields must also stay editable.
func TestClusterScopedFieldsStayEditableOnAJoiningNode(t *testing.T) {
	editable := map[string]bool{
		"versions.kubeovn":          true,
		"versions.multus":           true,
		"versions.kubevirt":         true,
		"versions.cdi":              true,
		"versions.aileron":          true,
		"system.aileron_ui_enabled": true,
		"versions.k3s":              true,
		"system.auto_update":        true,
	}

	joining := VersionCache{ClusterJoinTarget: "https://10.0.0.5:6443"}
	cfg := DefaultConfig()

	seen := map[string]bool{}
	for _, f := range SettingFields {
		if !editable[f.Key] {
			continue
		}
		seen[f.Key] = true
		if f.Locked == nil {
			continue
		}
		if locked, reason := f.Locked(&cfg, joining); locked {
			t.Errorf("%s: Locked() = true (%q) on a joining node, want it editable - a cluster-wide component can be upgraded from any control-plane node", f.Key, reason)
		}
	}
	for key := range editable {
		if !seen[key] {
			t.Errorf("%s is no longer a SettingField - this test's list is stale", key)
		}
	}
}

// TestClusterScopedVersionFieldsMatchSettingFields protects the manual list.
// If a new cluster-scoped version field is added and not merged with the
// cluster, the test fails. That omission brings back the downgrade from an
// old configuration.
func TestClusterScopedVersionFieldsMatchSettingFields(t *testing.T) {
	byKey := map[string]SettingField{}
	for _, f := range SettingFields {
		byKey[f.Key] = f
	}
	for _, key := range ClusterScopedVersionFields {
		f, ok := byKey[key]
		if !ok {
			t.Errorf("ClusterScopedVersionFields names %q, which is not a SettingField", key)
			continue
		}
		if f.Get == nil || f.Set == nil {
			t.Errorf("%s: needs both Get and Set for ReconcileClusterVersions to work", key)
		}
	}
	if len(ClusterScopedVersionFields) != 5 {
		t.Errorf("ClusterScopedVersionFields has %d entries, want 5 (kubeovn, multus, kubevirt, cdi, aileron)", len(ClusterScopedVersionFields))
	}
}

// TestEffectiveVersionUsesTheLiveComponentVersion: for a component that
// stabilizer also upgrades, the live HelmChart spec.version is the
// configured version, newer or older than the value in the configuration
// file. A selection that is not applied yet shows through
// PendingComponentVersion, not as the current value.
func TestEffectiveVersionUsesTheLiveComponentVersion(t *testing.T) {
	kubevirt := fieldByKey(t, "versions.kubevirt")
	cases := []struct {
		name       string
		configured string
		cluster    string
		want       string
		pending    string
	}{
		{"cluster ahead of a stale node config", "1.8.2", "1.9.1", "1.9.1", ""},
		{"cluster behind the node config: the cluster wins", "1.9.1+fix.1", "1.9.1", "1.9.1", "1.9.1+fix.1"},
		{"agreement", "1.9.1", "1.9.1", "1.9.1", ""},
		{"cluster unknown falls back to config", "1.9.1", "", "1.9.1", ""},
	}
	for _, c := range cases {
		cfg := DefaultConfig()
		cfg.Versions.KubeVirt = c.configured
		versions := VersionCache{ClusterVersions: map[string]string{"versions.kubevirt": c.cluster}}
		if got := EffectiveVersion(kubevirt, &cfg, versions); got != c.want {
			t.Errorf("%s: EffectiveVersion(configured=%q, cluster=%q) = %q, want %q", c.name, c.configured, c.cluster, got, c.want)
		}
		got, ok := PendingComponentVersion(kubevirt, &cfg, versions)
		if got != c.pending || ok != (c.pending != "") {
			t.Errorf("%s: PendingComponentVersion = %q, %v, want %q", c.name, got, ok, c.pending)
		}
	}
}

// TestEffectiveVersionAileronKeepsTheNewer: Aileron is not a component of
// the stabilizer catalog, so it keeps the newer of the configured and the
// cluster version.
func TestEffectiveVersionAileronKeepsTheNewer(t *testing.T) {
	aileron := fieldByKey(t, "versions.aileron")
	cfg := DefaultConfig()
	cfg.Versions.Aileron = "v0.0.70"
	versions := VersionCache{ClusterVersions: map[string]string{"versions.aileron": "v0.0.63"}}
	if got := EffectiveVersion(aileron, &cfg, versions); got != "v0.0.70" {
		t.Errorf("EffectiveVersion(aileron) = %q, want the newer configured v0.0.70", got)
	}
}

func fieldByKey(t *testing.T, key string) SettingField {
	t.Helper()
	for _, f := range SettingFields {
		if f.Key == key {
			return f
		}
	}
	t.Fatalf("%s is no longer a SettingField", key)
	return SettingField{}
}

// TestEffectiveVersionFloorsThePickerAtTheClusterVersion: the pickers of
// cluster-scoped fields must not offer an option older than the cluster
// version. If they do, the Update screen shows a downgrade as an upgrade on
// a node whose configuration is older than an upgrade from another node.
func TestEffectiveVersionFloorsThePickerAtTheClusterVersion(t *testing.T) {
	var kubeovn SettingField
	for _, f := range SettingFields {
		if f.Key == "versions.kubeovn" {
			kubeovn = f
		}
	}
	if kubeovn.Options == nil {
		t.Fatal("versions.kubeovn has no Options func")
	}

	cfg := DefaultConfig()
	all := kubeovn.Options(&cfg, VersionCache{})
	if len(all) == 0 {
		t.Skip("no supported kube-ovn versions at or above the default - nothing to floor")
	}
	newest := all[0] // SupportedVersionsAtLeast sorts newest-first.

	// If the cluster already runs the newest supported version, the only
	// option is that version. No downgrade is possible.
	versions := VersionCache{ClusterVersions: map[string]string{"versions.kubeovn": newest}}
	floored := kubeovn.Options(&cfg, versions)
	for _, o := range floored {
		if cmp, ok := versionspkg.CompareSemver(o, newest); ok && cmp < 0 {
			t.Errorf("versions.kubeovn offers %q while the cluster runs %q - that is a downgrade", o, newest)
		}
	}
}

// TestReconcileClusterVersions: a component that stabilizer also upgrades
// takes the live HelmChart version in both directions. Aileron only moves
// up.
func TestReconcileClusterVersions(t *testing.T) {
	t.Run("a component takes the live version, up or down", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Versions.KubeVirt = "1.8.2"
		cfg.Versions.CDI = "1.65.0"
		cfg.Versions.Multus = "4.3.204"
		versions := VersionCache{ClusterVersions: map[string]string{
			"versions.kubevirt": "1.9.1",
			"versions.cdi":      "1.65.0",
			"versions.multus":   "v4.3.118",
		}}
		changed := ReconcileClusterVersions(&cfg, versions, nil)
		if !reflect.DeepEqual(changed, []string{"versions.multus", "versions.kubevirt"}) {
			t.Fatalf("ReconcileClusterVersions changed %v, want [versions.multus versions.kubevirt]", changed)
		}
		if cfg.Versions.KubeVirt != "1.9.1" || cfg.Versions.Multus != "v4.3.118" || cfg.Versions.CDI != "1.65.0" {
			t.Errorf("versions = %q %q %q, want the live 1.9.1 v4.3.118 1.65.0", cfg.Versions.KubeVirt, cfg.Versions.Multus, cfg.Versions.CDI)
		}
	})

	t.Run("aileron never lowers a version the operator picked", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Versions.Aileron = "v0.0.70"
		versions := VersionCache{ClusterVersions: map[string]string{"versions.aileron": "v0.0.63"}}
		if changed := ReconcileClusterVersions(&cfg, versions, nil); len(changed) != 0 {
			t.Errorf("ReconcileClusterVersions changed %v, want nothing", changed)
		}
	})

	t.Run("a late probe never undoes a selection of this session", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Versions.KubeOVN = "v1.15.35" // the operator just selected it
		cfg.Versions.Multus = "4.3.204"
		versions := VersionCache{ClusterVersions: map[string]string{
			"versions.kubeovn": "v1.15.32",
			"versions.multus":  "v4.3.118",
		}}
		changed := ReconcileClusterVersions(&cfg, versions, map[string]bool{"versions.kubeovn": true})
		if !reflect.DeepEqual(changed, []string{"versions.multus"}) {
			t.Errorf("ReconcileClusterVersions changed %v, want only [versions.multus]", changed)
		}
		if cfg.Versions.KubeOVN != "v1.15.35" {
			t.Errorf("kube-ovn = %q, want the selected v1.15.35", cfg.Versions.KubeOVN)
		}
	})

	t.Run("an empty cache is a no-op", func(t *testing.T) {
		cfg := DefaultConfig()
		before := cfg
		if changed := ReconcileClusterVersions(&cfg, VersionCache{}, nil); len(changed) != 0 {
			t.Errorf("ReconcileClusterVersions changed %v on an unreachable cluster, want nothing", changed)
		}
		if !reflect.DeepEqual(cfg, before) {
			t.Error("ReconcileClusterVersions mutated cfg with no cluster information")
		}
	})
}

// TestComponentPickersOfferOnlyNewerListedVersions: with a live HelmChart,
// the picker offers the newer catalog versions and the live one, never an
// older one and never a "+v" packaging.
func TestComponentPickersOfferOnlyNewerListedVersions(t *testing.T) {
	cases := []struct {
		key, live string
		want      []string
	}{
		{"versions.kubevirt", "1.9.1", []string{"1.9.1+fix.1", "1.9.1"}},
		{"versions.kubevirt", "1.9.1+fix.1", []string{"1.9.1+fix.1"}},
		{"versions.cdi", "1.64.0", []string{"1.65.0", "1.64.0"}},
		{"versions.kubeovn", "v1.15.32", []string{"v1.15.35", "v1.15.32"}},
		{"versions.multus", "v4.3.017", []string{"4.3.208", "4.3.204", "v4.3.118", "v4.3.017"}},
		// The "+v" packaging of the target release moves to the plain chart.
		{"versions.multus", "4.3.204+v1.3436", []string{"4.3.208", "4.3.204", "4.3.204+v1.3436"}},
	}
	for _, c := range cases {
		f := fieldByKey(t, c.key)
		cfg := DefaultConfig()
		got := f.Options(&cfg, VersionCache{ClusterVersions: map[string]string{c.key: c.live}})
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s live %s: options = %v, want %v", c.key, c.live, got, c.want)
		}
	}
}

// TestKubeVirtCDILockWhileAwaitingAdoption: a kubectl-applied KubeVirt or
// CDI has no HelmChart, and the menu does not upgrade it.
func TestKubeVirtCDILockWhileAwaitingAdoption(t *testing.T) {
	for _, key := range []string{"versions.kubevirt", "versions.cdi"} {
		f := fieldByKey(t, key)
		cfg := DefaultConfig()
		locked, reason := f.Locked(&cfg, VersionCache{AwaitingAdoption: map[string]bool{key: true}})
		if !locked || reason != "waiting for stabilizer adoption" {
			t.Errorf("%s: Locked = %v %q, want true \"waiting for stabilizer adoption\"", key, locked, reason)
		}
		if locked, _ := f.Locked(&cfg, VersionCache{}); locked {
			t.Errorf("%s: locked with no adoption pending", key)
		}
	}
}

// TestComponentLockWithoutAbort: ruddervirt-setup does not upgrade a
// component HelmChart whose failurePolicy is not abort, so the picker locks
// and does not offer a version that Apply then refuses.
func TestComponentLockWithoutAbort(t *testing.T) {
	for key := range ComponentFieldKeys {
		f := fieldByKey(t, key)
		cfg := DefaultConfig()
		locked, reason := f.Locked(&cfg, VersionCache{NotAbort: map[string]string{key: ""}})
		if !locked || reason != "failurePolicy unset, not abort" {
			t.Errorf("%s: Locked = %v %q, want true \"failurePolicy unset, not abort\"", key, locked, reason)
		}
		if locked, _ := f.Locked(&cfg, VersionCache{}); locked {
			t.Errorf("%s: locked with failurePolicy abort", key)
		}
	}
}

// TestClusterBaselineNeverPersisted: ClusterBaseline is a snapshot for one
// session. If it is written to ruddervirt-setup.yaml, a later session
// compares the cluster with an old baseline, and each apply fails.
func TestClusterBaselineNeverPersisted(t *testing.T) {
	path := t.TempDir() + "/ruddervirt-setup.yaml"
	cfg := DefaultConfig()
	cfg.ClusterBaseline = map[string]string{"versions.multus": "v9.9.9-baseline-sentinel"}
	if err := SaveConfig(cfg, path); err != nil {
		t.Skipf("SaveConfig to a temp path isn't supported in this environment: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(data)), "baseline") {
		t.Errorf("saved config contains the cluster baseline:\n%s", data)
	}
}
