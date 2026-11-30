// SPDX-License-Identifier: GPL-3.0-only

package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	"ruddervirt-setup/internal/components"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/k3s"
	"ruddervirt-setup/internal/network"
	"ruddervirt-setup/internal/storage"
	versionspkg "ruddervirt-setup/internal/versions"
)

const (
	// ConfigPath is the file that stores Config. root owns it, so writes go
	// through WritePrivileged and not a direct os.WriteFile.
	ConfigPath = "/etc/ruddervirt/ruddervirt-setup.yaml"
	// ZincatiConfigPath is the same drop-in path that server.bu writes when
	// the image is built. Thus this TUI and the Ignition default use one
	// definition.
	ZincatiConfigPath = "/etc/zincati/config.d/99-ruddervirt-updates.toml"
)

type SystemConfig struct {
	AutoUpdate bool `yaml:"auto_update"`
	// PasswordChanged records that the admin password is no longer the
	// public default from server.bu (see checkPasswordChangedCmd in
	// password.go). When it is true, "configure" does not read /etc/shadow
	// again each time.
	PasswordChanged bool `yaml:"password_changed"`
	// RootLocked records that the root password is locked (see
	// internal/password.LockRootAccount). Current images never give root a
	// password. But nodes from an earlier image got the same public default
	// hash as admin. Thus "configure" reads /etc/shadow again until this is
	// true. Without this field, a node with a changed admin password
	// (PasswordChanged=true) never gets to the lock step.
	RootLocked bool `yaml:"root_locked"`
	// HostnameDeclared records that the operator set a hostname that is not
	// the server.bu default, or kept the default on purpose (see
	// internal/hostname.HostnameIsDefault). When it is true, "configure"
	// does not read the live hostname again.
	HostnameDeclared bool `yaml:"hostname_declared"`
	// AileronUIEnabled sets the aileronUI.enabled Helm value (see
	// applyAileron in aileron_bridge.go). The default is true. But the chart
	// marks the UI as unauthenticated (no login), and the UI can create and
	// delete VMs and open any console. On a network that is not trusted, the
	// operator can turn it off.
	AileronUIEnabled bool `yaml:"aileron_ui_enabled"`
}

type VersionsConfig struct {
	K3s      string `yaml:"k3s"`
	KubeVirt string `yaml:"kubevirt"`
	CDI      string `yaml:"cdi"`
	Aileron  string `yaml:"aileron"`
	KubeOVN  string `yaml:"kubeovn"`
	Multus   string `yaml:"multus"`
}

// StorageConfig.Engine selects the storage layer that prepareStorageStep and
// prepareK3sStep set up: "rook-ceph", "longhorn", or "openebs" (LVM
// LocalPV). After the disk is prepared for an engine, the choice is locked
// (see the Locked function of the storage.engine SettingField below). A
// change of engine on a node that can hold VM data is not a supported
// migration.
type StorageConfig struct {
	Engine string `yaml:"engine"`
}

// StabilizerConfig holds only the values that are not secret and that are
// necessary to apply the stabilizer HelmChart again, for example for a later
// version change. The NATS credentials and the Nebula mesh identity are
// never stored here, or anywhere in Config. See pendingStabilizer* in
// internal/stabilizer/stabilizer.go.
type StabilizerConfig struct {
	Zone    string `yaml:"zone"`
	NatsURL string `yaml:"nats_url"`
	Version string `yaml:"version"`
}

type Config struct {
	Network    network.NetworkConfig `yaml:"network"`
	System     SystemConfig          `yaml:"system"`
	Versions   VersionsConfig        `yaml:"versions"`
	Storage    StorageConfig         `yaml:"storage"`
	Stabilizer StabilizerConfig      `yaml:"stabilizer"`

	// ClusterBaseline exists only at runtime and is never saved. It holds
	// the cluster-scoped versions (with the same keys as
	// VersionCache.ClusterVersions) that this session read from the live
	// cluster when it started. This is what the operator saw when they
	// selected versions and pressed Apply.
	//
	// Package main attaches it to the cfg for the install pipeline (see
	// model.installCfg). Each cluster-wide step reads the cluster again
	// immediately before it writes. If a component is no longer at this
	// baseline, the step stops (see clusterVersionConflict in
	// k3s_bridge.go). Thus an upgrade from another node during the session
	// makes this apply fail, and the apply does not overwrite it. A nil map
	// or a missing key means that the session never read that version. Then
	// only the "never downgrade" check applies.
	ClusterBaseline map[string]string `yaml:"-"`
}

func DefaultConfig() Config {
	return Config{
		Network: network.NetworkConfig{
			InterfaceName: "", // auto-detected at startup/install time if empty
			Addressing:    "dhcp",
			StaticIP:      "",
			Prefix:        24,
			Gateway:       "",
			DNSServers:    []string{"1.1.1.1", "8.8.8.8"},
			PodCIDR:       "10.42.0.0/16",
			SvcCIDR:       "10.43.0.0/16",
		},
		System: SystemConfig{
			AutoUpdate:       true,
			AileronUIEnabled: true,
		},
		Versions: VersionsConfig{
			K3s:      versionspkg.DefaultK3sVersion,
			KubeVirt: versionspkg.DefaultKubeVirtVersion,
			CDI:      versionspkg.DefaultCDIVersion,
			Aileron:  versionspkg.DefaultAileronVersion,
			KubeOVN:  versionspkg.DefaultKubeOVNVersion,
			Multus:   versionspkg.DefaultMultusVersion,
		},
		Storage: StorageConfig{
			Engine: "openebs",
		},
		Stabilizer: StabilizerConfig{
			Version: versionspkg.DefaultStabilizerVersion,
		},
	}
}

// LoadConfig reads path and puts it over the defaults. A missing file is not
// an error. It means that the operator did not change anything yet.
//
// The file is written only on an explicit save (see SaveConfig). root owns
// /etc/ruddervirt, so a write at startup, before the TUI shows anything,
// causes an unexpected password prompt.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}

	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return DefaultConfig(), err
	}
	return cfg, nil
}

// ConfigSaved reports whether ConfigPath exists, which means that the
// operator saved Settings at least one time with "configure". The "Services"
// summary of the home screen shows only if it is true, because systemctl and
// kubectl probes on a system with no configuration give wrong information.
// It is a variable (like exec.DefaultRunner), so tests can replace it and do
// not need the real /etc/ruddervirt path.
var ConfigSaved = func() bool {
	_, err := os.Stat(ConfigPath)
	return err == nil
}

// SaveConfig writes cfg to path with WritePrivileged. root owns
// /etc/ruddervirt, so WritePrivileged writes a temporary file first and
// moves it into place with a privileged command.
func SaveConfig(cfg Config, path string) error {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	return WritePrivileged(path, data)
}

// WriteZincatiConfig changes the update agent of Fedora CoreOS between its
// weekly window at Saturday midnight (the server.bu default) and fully off.
// It writes the one Zincati drop-in that this project owns.
func WriteZincatiConfig(autoUpdate bool, path string) error {
	content := `[updates]
enabled = false
`
	if autoUpdate {
		content = `[updates]
enabled = true
strategy = "periodic"

[updates.periodic]
time_zone = "US/Eastern"

[[updates.periodic.window]]
days = [ "Sat" ]
start_time = "00:00"
length_minutes = 60
`
	}
	return WritePrivileged(path, []byte(content))
}

// WritePrivileged writes data to a temporary file and moves it to path with
// a privileged command. Thus callers do not need write access to the parent
// directory of path.
func WritePrivileged(path string, data []byte) error {
	tmp, err := os.CreateTemp("", "ruddervirt-setup-*")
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
	// os.CreateTemp uses mode 0600 by default. These files are configuration
	// and environment files that must be readable. They are not secrets, so
	// give them the same mode as k3s.service.
	if err := os.Chmod(tmpPath, 0644); err != nil {
		return err
	}

	if out, err := exec.RunPrivileged("/usr/bin/mkdir", "-p", filepath.Dir(path)).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	if out, err := exec.RunPrivileged("/usr/bin/mv", tmpPath, path).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	// The temporary file was created in /tmp by the user who runs the tool
	// (not root). The rename above keeps that owner and the SELinux label of
	// /tmp (tmp_t). Each file has mode 0644, so the plain permission checks
	// pass for root.
	//
	// But Fedora CoreOS enforces SELinux. If a service in its own domain
	// reads a tmp_t file, SELinux rejects it with EACCES ("Permission
	// denied") at boot. An example is systemd-modules-load with a
	// modules-load.d drop-in. Thus set both attributes now, so that the
	// moved file is root:root and has the context of its target path.
	if out, err := exec.RunPrivileged("/usr/bin/chown", "root:root", path).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	if out, err := exec.RunPrivileged("/usr/sbin/restorecon", path).CombinedOutput(); err != nil {
		// A failure here is not fatal. Only SELinux hosts (Fedora CoreOS)
		// need a relabel. A failure on a permissive or development host must
		// not block the configuration write.
		_ = out
	}
	return nil
}

// VersionCache carries the k3s and aileron version results that the model is
// fetching, and other live cluster state, into SettingField.Options and
// SettingField.Locked. Thus those functions read the data from this
// parameter and not from a package-level global.
type VersionCache struct {
	K3s     []string
	Aileron []string
	// StabilizerDetected is true when a HelmChart with the name "stabilizer"
	// exists on the cluster (see internal/aileron.StabilizerChartPresent).
	// It locks the Aileron SettingFields below.
	StabilizerDetected bool
	// ClusterJoinTarget is not empty on a node that joined an existing
	// cluster (see internal/k3s.NodeMembership, which package main keeps as
	// cachedClusterJoinTarget). On this screen it is only information. The
	// home screen shows it, and the install pipeline uses it to skip the
	// cluster-wide steps. It is not a reason to lock a cluster-scoped field.
	// See ClusterVersions below.
	ClusterJoinTarget string
	// ClusterVersions maps a cluster-scoped SettingField.Key to the version
	// of that component that runs on the live cluster (cachedClusterVersions
	// in package main, from internal/status.FetchClusterComponentVersions).
	// An empty or missing value means "unknown": not installed, not
	// reachable, or k3s is not running yet. It is never a version.
	//
	// Each cluster-scoped component is one object for the full cluster. Thus
	// any control-plane node can upgrade it, and the rest of the cluster
	// gets the change automatically. The node that did the upgrade was not
	// the problem. The problem was that each node read "the current version"
	// from its own ruddervirt-setup.yaml. A joining node showed the defaults
	// of its image. Each node other than the one that did an upgrade kept an
	// old value and could apply it again, which is a downgrade. The running
	// version now comes from the cluster, so the problem cannot occur. These
	// fields stay editable on all nodes, and clusterVersionFloor below
	// merges the values.
	ClusterVersions map[string]string
	// AwaitingAdoption holds the field keys (versions.kubevirt,
	// versions.cdi) of a component that runs from a kubectl apply of an
	// older ruddervirt-setup and has no HelmChart yet. ruddervirt-setup does
	// not upgrade it, because stabilizer adopts it first. The field locks.
	AwaitingAdoption map[string]bool
	// NotAbort maps a component field key to the live spec.failurePolicy of
	// its HelmChart, when that policy is not "abort" ("" means not set).
	// ruddervirt-setup does not upgrade such a HelmChart, so the field
	// locks. A multus HelmChart from an older ruddervirt-setup has no
	// failurePolicy.
	NotAbort map[string]string
}

// ComponentFieldKeys maps the SettingField key of each component that
// stabilizer also upgrades to its key in the stabilizer catalog
// (internal/components). For these fields, the live HelmChart spec.version
// is the configured version, and the pickers offer only newer listed
// versions.
var ComponentFieldKeys = map[string]string{
	"versions.kubeovn":  components.KubeOVN,
	"versions.multus":   components.Multus,
	"versions.kubevirt": components.KubeVirt,
	"versions.cdi":      components.CDI,
}

// componentOptions returns the picker options of a component field: the
// listed versions newer than the version in effect, newest first, then the
// version in effect. Thus the picker never offers a downgrade, and the
// current value stays selectable.
func componentOptions(key string, c *Config, get func(*Config) string, versions VersionCache) []string {
	comp := components.MustGet(ComponentFieldKeys[key])
	current := clusterVersionFloor(key, get(c), versions)
	out := comp.NewerListed(current)
	if current != "" {
		out = append(out, current)
	}
	return out
}

// componentLocked locks a component field when ruddervirt-setup cannot
// upgrade its HelmChart: a KubeVirt or CDI install that has no HelmChart yet
// (it waits for stabilizer adoption), or a HelmChart whose failurePolicy is
// not abort. components.PlanVersionPatch refuses the second case, so the
// picker does not offer a version that Apply then refuses.
func componentLocked(key string) func(c *Config, versions VersionCache) (bool, string) {
	return func(c *Config, versions VersionCache) (bool, string) {
		if versions.AwaitingAdoption[key] {
			return true, components.AwaitingAdoptionMessage
		}
		if policy, ok := versions.NotAbort[key]; ok {
			if policy == "" {
				policy = "unset"
			}
			return true, fmt.Sprintf("failurePolicy %s, not abort", policy)
		}
		return false, ""
	}
}

// SettingField connects one editable row of the Settings screen to the
// Config field that it reads and writes. Text fields use Get and Set with
// validation. Boolean fields use toggle, which changes the value immediately
// on Enter with no edit step.
type SettingField struct {
	Key   string
	Label string
	Get   func(cfg *Config) string
	Set   func(cfg *Config, val string) error
	// Options, if not nil, makes this a select field. Enter opens a picker
	// with the values that Options returns, not a free-text edit box. The
	// values are calculated each time and not stored on the field, because
	// they can depend on live state (the NICs found, the k3s releases
	// fetched).
	Options      func(cfg *Config, versions VersionCache) []string
	Advanced     bool // hidden behind the Settings screen's "Advanced settings" toggle
	StaticOnly   bool // only shown (nested under "IP addressing") when Network.Addressing == "static"
	NetworkSetup bool // hidden behind the "Local physical network setup" toggle
	// UpdateScreen moves the field from Settings to the Update screen (see
	// UpdateRows in internal/tui/screens/update.go). Thus all upgrades are
	// in one place, separate from the usual settings.
	UpdateScreen bool
	// Locked, if not nil, can make the field read-only for a time. Enter
	// then does nothing, and the row shows the returned reason. The operator
	// cannot edit or select a new value. nil, the default for the existing
	// fields, always means editable.
	Locked func(cfg *Config, versions VersionCache) (bool, string)
}

func parseRequiredIP(name, val string) (string, error) {
	val = strings.TrimSpace(val)
	if net.ParseIP(val) == nil {
		return "", fmt.Errorf("%s must be a valid IP address", name)
	}
	return val, nil
}

func parseCIDRField(name, val string) (string, error) {
	val = strings.TrimSpace(val)
	if _, _, err := net.ParseCIDR(val); err != nil {
		return "", fmt.Errorf("%s must be a valid CIDR (e.g. 10.42.0.0/16)", name)
	}
	return val, nil
}

func parsePrefixLen(val string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(val))
	if err != nil || n < 1 || n > 32 {
		return 0, fmt.Errorf("prefix length must be a number between 1 and 32")
	}
	return n, nil
}

func parseDNSList(val string) ([]string, error) {
	var out []string
	for _, p := range strings.Split(val, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if net.ParseIP(p) == nil {
			return nil, fmt.Errorf("dns servers must be a comma-separated list of valid IPs")
		}
		out = append(out, p)
	}
	return out, nil
}

// stabilizerLocked is the Locked function of both Aileron SettingFields. If
// a separate "stabilizer" Helm chart owns aileron (see
// internal/aileron.StabilizerChartPresent), ruddervirt-setup must not change
// it. prepareK3sStep (k3s_bridge.go) does the same check at apply time, so
// the interactive picker is not the only guard.
func stabilizerLocked(c *Config, versions VersionCache) (bool, string) {
	if versions.StabilizerDetected {
		return true, "managed by stabilizer"
	}
	return false, ""
}

// ClusterScopedVersionFields lists, by SettingField.Key, the version fields
// whose value is one object for the full cluster and not the state of this
// node. The order is the order in which internal/status probes them. It is
// exported so that package main can merge exactly these with the live
// cluster. It also lets a test find a new cluster-scoped field that is not
// in this list.
//
// versions.k3s is not in the list on purpose. The k3s binary is different on
// each node (/usr/local/bin/k3s, installed by InstallK3sStep). Thus each
// server is upgraded by itself, and its configured value is already correct
// for this node.
var ClusterScopedVersionFields = []string{
	"versions.kubeovn",
	"versions.multus",
	"versions.kubevirt",
	"versions.cdi",
	"versions.aileron",
}

// clusterVersionFloor is the value that the picker of a cluster-scoped field
// must use as "current": the newer of the configured value of this node and
// the version that runs on the cluster. Both cases are important.
//
// If the cluster value is newer, the function uses it. Thus a node with an
// old configuration sees the real version, and never offers an "upgrade" to
// a version older than the one that runs. This includes a node that just
// joined, whose configuration has only the defaults of its image.
//
// If the configured value is newer, the function keeps it. This makes the
// merge free of races. A version that the operator just selected is always
// >= the cluster version, so a cluster probe after the selection can never
// undo it.
//
// versions.NewerVersion applies the same rule at apply time.
//
// The components that stabilizer also upgrades (ComponentFieldKeys) are
// different. Their live HelmChart spec.version is the truth, and the last
// write wins: when the cluster reports a version, that is the value, newer
// or older than the configured one. Only when the cluster reports nothing
// (no HelmChart yet, or no API) is the configured value used.
func clusterVersionFloor(key, configured string, versions VersionCache) string {
	if _, ok := ComponentFieldKeys[key]; ok {
		if live := versions.ClusterVersions[key]; live != "" {
			return live
		}
		return configured
	}
	return versionspkg.NewerVersion(configured, versions.ClusterVersions[key])
}

// PendingComponentVersion reports a version that the operator selected for
// a component field and that is newer than the live version: the next Apply
// patches spec.version to it. ok is false for every other field.
func PendingComponentVersion(f SettingField, cfg *Config, versions VersionCache) (string, bool) {
	if _, isComponent := ComponentFieldKeys[f.Key]; !isComponent {
		return "", false
	}
	live := versions.ClusterVersions[f.Key]
	configured := f.Get(cfg)
	if live == "" || configured == "" || configured == live {
		return "", false
	}
	if cmp, ok := components.CompareVersions(configured, live); ok && cmp > 0 {
		return configured, true
	}
	return "", false
}

var SettingFields = []SettingField{
	{
		Key: "network.interface_name", Label: "Network interface (internet-facing)", NetworkSetup: true,
		Get: func(c *Config) string { return c.Network.InterfaceName },
		Options: func(c *Config, versions VersionCache) []string {
			ifaces, _ := network.ListNetworkInterfaces()
			return ifaces
		},
		Set: func(c *Config, v string) error {
			c.Network.InterfaceName = v
			return nil
		},
	},
	{
		Key: "network.addressing", Label: "IP addressing", NetworkSetup: true,
		Get:     func(c *Config) string { return c.Network.Addressing },
		Options: func(c *Config, versions VersionCache) []string { return []string{"dhcp", "static"} },
		Set: func(c *Config, v string) error {
			c.Network.Addressing = v
			return nil
		},
	},
	{
		// The UI shows this field only for static addressing (see
		// screens.SettingsModel.Rows), so the validation can stay strict.
		Key: "network.static_ip", Label: "Static IP", StaticOnly: true,
		Get: func(c *Config) string { return c.Network.StaticIP },
		Set: func(c *Config, v string) error {
			s, err := parseRequiredIP("static IP", v)
			if err != nil {
				return err
			}
			c.Network.StaticIP = s
			return nil
		},
	},
	{
		Key: "network.prefix", Label: "Prefix length", StaticOnly: true,
		Get: func(c *Config) string { return strconv.Itoa(c.Network.Prefix) },
		Set: func(c *Config, v string) error {
			n, err := parsePrefixLen(v)
			if err != nil {
				return err
			}
			c.Network.Prefix = n
			return nil
		},
	},
	{
		Key: "network.gateway", Label: "Gateway", StaticOnly: true,
		Get: func(c *Config) string { return c.Network.Gateway },
		Set: func(c *Config, v string) error {
			s, err := parseRequiredIP("gateway", v)
			if err != nil {
				return err
			}
			c.Network.Gateway = s
			return nil
		},
	},
	{
		Key: "network.dns_servers", Label: "DNS servers (comma-separated)", StaticOnly: true,
		Get: func(c *Config) string { return strings.Join(c.Network.DNSServers, ", ") },
		Set: func(c *Config, v string) error {
			list, err := parseDNSList(v)
			if err != nil {
				return err
			}
			if len(list) == 0 {
				return fmt.Errorf("at least one DNS server is required for static addressing")
			}
			c.Network.DNSServers = list
			return nil
		},
	},
	{
		Key: "network.pod_cidr", Label: "Pod CIDR", Advanced: true,
		Get: func(c *Config) string { return c.Network.PodCIDR },
		Set: func(c *Config, v string) error {
			s, err := parseCIDRField("pod CIDR", v)
			if err != nil {
				return err
			}
			c.Network.PodCIDR = s
			return nil
		},
	},
	{
		Key: "network.svc_cidr", Label: "Service CIDR", Advanced: true,
		Get: func(c *Config) string { return c.Network.SvcCIDR },
		Set: func(c *Config, v string) error {
			s, err := parseCIDRField("service CIDR", v)
			if err != nil {
				return err
			}
			c.Network.SvcCIDR = s
			return nil
		},
	},
	{
		Key: "system.auto_update", Label: "Automatic OS package updates",
		Get: func(c *Config) string {
			if c.System.AutoUpdate {
				return "on"
			}
			return "off"
		},
		Options: func(c *Config, versions VersionCache) []string { return []string{"on", "off"} },
		Set: func(c *Config, v string) error {
			c.System.AutoUpdate = v == "on"
			return nil
		},
	},
	{
		Key: "versions.k3s", Label: "k3s", UpdateScreen: true,
		Get: func(c *Config) string { return c.Versions.K3s },
		Options: func(c *Config, versions VersionCache) []string {
			// k3s does not support downgrades, so never offer a version
			// older than the configured version. That is the same as "the
			// installed version", but it is also available before the first
			// install.
			var available []string
			for _, v := range versions.K3s {
				cmp, ok := k3s.CompareK3sVersions(v, c.Versions.K3s)
				if ok && cmp < 0 {
					continue
				}
				available = append(available, v)
			}
			return available
		},
		Set: func(c *Config, v string) error {
			c.Versions.K3s = v
			return nil
		},
	},
	{
		Key: "versions.kubeovn", Label: "kube-ovn", UpdateScreen: true,
		Get: func(c *Config) string { return c.Versions.KubeOVN },
		Options: func(c *Config, versions VersionCache) []string {
			// The versions come from the stabilizer catalog
			// (internal/components), like Multus, KubeVirt, and CDI below.
			// They are not downloaded. A CNI component must never use an
			// upstream release that was not tested.
			return componentOptions("versions.kubeovn", c, func(c *Config) string { return c.Versions.KubeOVN }, versions)
		},
		Set: func(c *Config, v string) error {
			c.Versions.KubeOVN = v
			return nil
		},
		Locked: componentLocked("versions.kubeovn"),
	},
	{
		Key: "versions.multus", Label: "Multus", UpdateScreen: true,
		Get: func(c *Config) string { return c.Versions.Multus },
		Options: func(c *Config, versions VersionCache) []string {
			// The same catalog reason as versions.kubeovn above.
			return componentOptions("versions.multus", c, func(c *Config) string { return c.Versions.Multus }, versions)
		},
		Set: func(c *Config, v string) error {
			c.Versions.Multus = v
			return nil
		},
		Locked: componentLocked("versions.multus"),
	},
	{
		Key: "versions.kubevirt", Label: "KubeVirt", UpdateScreen: true,
		Get: func(c *Config) string { return c.Versions.KubeVirt },
		Options: func(c *Config, versions VersionCache) []string {
			return componentOptions("versions.kubevirt", c, func(c *Config) string { return c.Versions.KubeVirt }, versions)
		},
		Set: func(c *Config, v string) error {
			c.Versions.KubeVirt = v
			return nil
		},
		Locked: componentLocked("versions.kubevirt"),
	},
	{
		Key: "versions.cdi", Label: "CDI", UpdateScreen: true,
		Get: func(c *Config) string { return c.Versions.CDI },
		Options: func(c *Config, versions VersionCache) []string {
			return componentOptions("versions.cdi", c, func(c *Config) string { return c.Versions.CDI }, versions)
		},
		Set: func(c *Config, v string) error {
			c.Versions.CDI = v
			return nil
		},
		Locked: componentLocked("versions.cdi"),
	},
	{
		Key: "versions.aileron", Label: "Aileron", UpdateScreen: true,
		Get: func(c *Config) string { return c.Versions.Aileron },
		Options: func(c *Config, versions VersionCache) []string {
			// Aileron releases too often for a list that maintainers edit by
			// hand (not like KubeVirt and CDI). Thus the versions come from
			// GitHub, for the same reason as versions.k3s. Never offer a
			// downgrade from the configured version.
			floor := clusterVersionFloor("versions.aileron", c.Versions.Aileron, versions)
			var available []string
			for _, v := range versions.Aileron {
				cmp, ok := versionspkg.CompareSemver(v, floor)
				if ok && cmp < 0 {
					continue
				}
				available = append(available, v)
			}
			sort.SliceStable(available, func(i, j int) bool {
				cmp, ok := versionspkg.CompareSemver(available[i], available[j])
				return ok && cmp > 0
			})
			return available
		},
		Set: func(c *Config, v string) error {
			c.Versions.Aileron = v
			return nil
		},
		// This field locks when a HelmChart with the name "stabilizer" is on
		// the cluster. Then that chart sets the version, not
		// ruddervirt-setup. A joining node is not a reason to lock. See
		// VersionCache.ClusterVersions.
		Locked: stabilizerLocked,
	},
	{
		// When this is on, the UI has no login. See the doc comment of
		// AileronUIEnabled.
		Key: "system.aileron_ui_enabled", Label: "Aileron UI (no login required)",
		Get: func(c *Config) string {
			if c.System.AileronUIEnabled {
				return "on"
			}
			return "off"
		},
		Options: func(c *Config, versions VersionCache) []string { return []string{"on", "off"} },
		Set: func(c *Config, v string) error {
			c.System.AileronUIEnabled = v == "on"
			return nil
		},
		// The same reason as versions.aileron above. Both Aileron fields
		// lock together when a "stabilizer" chart is found. This field is
		// different from the version fields, because there is nothing to
		// merge with the cluster. It is a Helm value that the operator sets
		// on purpose. It is not a version that gets old and causes a
		// downgrade. It applies to the full cluster in the same way, so any
		// control-plane node can change it.
		Locked: stabilizerLocked,
	},
	{
		Key: "storage.engine", Label: "Storage engine", Advanced: true,
		Get:     func(c *Config) string { return c.Storage.Engine },
		Options: func(c *Config, versions VersionCache) []string { return []string{"openebs", "longhorn", "rook-ceph"} },
		Set: func(c *Config, v string) error {
			c.Storage.Engine = v
			return nil
		},
		// This field locks after the disk is prepared for an engine (see
		// storage.go). A change of engine on a node that can hold VM data is
		// not a supported migration.
		Locked: func(c *Config, versions VersionCache) (bool, string) {
			if storage.StorageEngineApplied() {
				return true, "locked — disk already prepared for " + c.Storage.Engine + ", reinstall OS to change"
			}
			return false, ""
		},
	},
}

// EffectiveVersion reports the version to show for f, and to compare its
// picker options with. For a cluster-scoped field, this is the newer of the
// configured value of this node and the version that runs on the cluster.
// For all other fields, it is the configured value.
//
// One function gives both the value column of the Update screen and its
// "upgrade available" arrow. Thus they always agree about what "current"
// means. When they did not agree, the arrow offered a version that the
// cluster already passed. Keys that are not cluster-scoped are never in
// VersionCache.ClusterVersions, so they do not change.
func EffectiveVersion(f SettingField, cfg *Config, versions VersionCache) string {
	return clusterVersionFloor(f.Key, f.Get(cfg), versions)
}

// ReconcileClusterVersions moves each cluster-scoped version in cfg to the
// version that the live cluster reports (clusterVersionFloor). It returns
// the keys that it changed.
//
// For Aileron it only raises values. It repairs a node whose configuration
// is older than an upgrade from another node. Without the repair, that node
// applies an older version again and downgrades the cluster.
//
// The components that stabilizer also upgrades (ComponentFieldKeys) take
// the live spec.version, also when it is lower than the configured one. The
// live HelmChart is the truth for them.
//
// The cluster probe runs asynchronously, so it can return after the
// operator selected a version. The keys in keep are the fields that the
// operator changed in this session, and the function never changes them.
// Thus a late probe cannot undo a selection.
//
// Callers save cfg when the returned slice is not empty. An empty slice
// means that this node already agreed with the cluster, and nothing was
// written.
func ReconcileClusterVersions(cfg *Config, versions VersionCache, keep map[string]bool) []string {
	var changed []string
	for _, f := range SettingFields {
		if _, ok := versions.ClusterVersions[f.Key]; !ok || keep[f.Key] {
			continue
		}
		current := f.Get(cfg)
		effective := clusterVersionFloor(f.Key, current, versions)
		if effective == current {
			continue
		}
		if err := f.Set(cfg, effective); err != nil {
			// Set can fail only on validation, and effective has the same
			// version shape as current. Skip this key and do not stop the
			// rest of the merge.
			continue
		}
		changed = append(changed, f.Key)
	}
	return changed
}
