// SPDX-License-Identifier: GPL-3.0-only

// Package k3s holds k3s install/config logic and its post-CNI
// orchestration (storage/kubevirt/aileron, once kube-ovn is healthy).
//
// Exported functions take ch/wrap/write (and, for PrepareK3sStep,
// stabilizerPresent/applyAileronFn) as parameters instead of reaching for
// package main directly, since this package has no access to it - callers
// inject them, same pattern as internal/storage and internal/manifests.
// Package main keeps thin adapters matching installStep{run, plan} - see
// k3s_bridge.go.
package k3s

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/kubevirt"
	"ruddervirt-setup/internal/manifests"
	"ruddervirt-setup/internal/multus"
	"ruddervirt-setup/internal/network"
	"ruddervirt-setup/internal/storage"
)

var k3sVersionPattern = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)(?:-rc(\d+))?\+k3s(\d+)$`)

type parsedK3sVersion struct {
	major, minor, patch, rc, build int
	hasRC                          bool
}

func ParseK3sVersion(v string) (parsedK3sVersion, bool) {
	m := k3sVersionPattern.FindStringSubmatch(v)
	if m == nil {
		return parsedK3sVersion{}, false
	}
	p := parsedK3sVersion{}
	p.major, _ = strconv.Atoi(m[1])
	p.minor, _ = strconv.Atoi(m[2])
	p.patch, _ = strconv.Atoi(m[3])
	if m[4] != "" {
		p.hasRC = true
		p.rc, _ = strconv.Atoi(m[4])
	}
	p.build, _ = strconv.Atoi(m[5])
	return p, true
}

// CompareK3sVersions returns >0 if a > b, 0 if equal, <0 if a < b (ok is
// false if either doesn't match k3s's vMAJOR.MINOR.PATCH[-rcN]+k3sBUILD tag
// format). A release candidate always sorts below its final release.
func CompareK3sVersions(a, b string) (int, bool) {
	pa, ok := ParseK3sVersion(a)
	if !ok {
		return 0, false
	}
	pb, ok := ParseK3sVersion(b)
	if !ok {
		return 0, false
	}
	if pa.major != pb.major {
		return pa.major - pb.major, true
	}
	if pa.minor != pb.minor {
		return pa.minor - pb.minor, true
	}
	if pa.patch != pb.patch {
		return pa.patch - pb.patch, true
	}
	if pa.hasRC != pb.hasRC {
		if pa.hasRC {
			return -1, true // a is a pre-release of b's final version
		}
		return 1, true // b is a pre-release of a's final version
	}
	if pa.hasRC && pa.rc != pb.rc {
		return pa.rc - pb.rc, true
	}
	if pa.build != pb.build {
		return pa.build - pb.build, true
	}
	return 0, true
}

// FetchK3sVersions lists k3s release tags from GitHub, newest first, for
// the Settings screen's version picker.
func FetchK3sVersions() ([]string, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest(http.MethodGet, "https://api.github.com/repos/k3s-io/k3s/releases", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "ruddervirt-setup")
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %s fetching k3s releases", resp.Status)
	}

	var releases []struct {
		TagName string `json:"tag_name"`
		Draft   bool   `json:"draft"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return nil, err
	}

	var versions []string
	for _, r := range releases {
		if r.Draft || r.TagName == "" {
			continue
		}
		// k3s release candidates are never appropriate to offer here.
		if p, ok := ParseK3sVersion(r.TagName); ok && p.hasRC {
			continue
		}
		versions = append(versions, r.TagName)
	}
	if len(versions) == 0 {
		return nil, fmt.Errorf("no k3s releases found")
	}

	// GitHub returns releases in publish-date order, interleaving k3s's
	// parallel minor branches - re-sort newest-first for a sane picker order.
	sort.SliceStable(versions, func(i, j int) bool {
		cmp, ok := CompareK3sVersions(versions[i], versions[j])
		if !ok {
			return false
		}
		return cmp > 0
	})

	return versions, nil
}

// installedK3sVersionPattern pulls the version token out of `k3s
// --version`'s first line, e.g. "k3s version v1.34.5+k3s1 (abcdef12)".
var installedK3sVersionPattern = regexp.MustCompile(`k3s version (\S+)`)

// parseInstalledK3sVersionOutput extracts and validates the version token
// from k3s --version's output - split out from InstalledK3sVersion so it's
// unit-testable without shelling out.
func parseInstalledK3sVersionOutput(out string) (string, bool) {
	m := installedK3sVersionPattern.FindStringSubmatch(out)
	if m == nil {
		return "", false
	}
	if _, ok := ParseK3sVersion(m[1]); !ok {
		return "", false
	}
	return m[1], true
}

// InstalledK3sVersion reports the version of the k3s binary currently at
// /usr/local/bin/k3s, if any. Deliberately does NOT use RunPrivileged: this
// may run before the operator confirms Apply, so it must never risk a sudo
// prompt fighting bubbletea's raw-terminal mode. ok is false if the binary
// is missing, fails to run, times out, or its output doesn't parse -
// callers treat that as "can't confirm it's already right." Exported:
// package main's hostnameLocked (hostname.go) depends on this.
func InstalledK3sVersion() (string, bool) {
	const binPath = "/usr/local/bin/k3s"
	if _, err := os.Stat(binPath); err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.DefaultRunner.Output(ctx, binPath, "--version")
	if err != nil {
		return "", false
	}
	return parseInstalledK3sVersionOutput(string(out))
}

// InstallK3sStep downloads the configured k3s binary version and
// overwrites /usr/local/bin/k3s, unless that version is already installed
// (see InstalledK3sVersion). version is already resolved
// (configured-or-default) - see package main's installK3sStep adapter.
func InstallK3sStep(version string, ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg) error {
	const destPath = "/usr/local/bin/k3s"

	if installed, ok := InstalledK3sVersion(); ok && installed == version {
		ch <- wrap(fmt.Sprintf("k3s %s already installed", version))
		return nil
	}

	ch <- wrap(fmt.Sprintf("Downloading k3s %s...", version))
	url := fmt.Sprintf(
		"https://github.com/k3s-io/k3s/releases/download/%s/k3s",
		strings.ReplaceAll(version, "+", "%2B"),
	)

	if err := DownloadToPrivilegedPath(url, destPath, 0755); err != nil {
		return err
	}

	ch <- wrap(fmt.Sprintf("k3s %s installed successfully", version))
	return nil
}

// DownloadFile downloads url to destPath, overwriting it. Exported:
// package main's selfupdate flow (update.go) reuses this for its own
// checksum-verified download.
//
// Runs under exec.StepContext, so an aborted pipeline stops the transfer
// mid-stream (callers download to a temp path and only mv it into place on
// success, so an aborted download never leaves a partial binary behind).
func DownloadFile(url, destPath string) error {
	req, err := http.NewRequestWithContext(exec.StepContext(), http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if exec.Aborted() {
			return exec.ErrAborted
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s downloading %s", resp.Status, url)
	}
	f, err := os.Create(destPath)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = io.Copy(f, resp.Body); err != nil && exec.Aborted() {
		return exec.ErrAborted
	}
	return err
}

// DownloadToPrivilegedPath downloads url to a local tmp file, chmods it to
// mode, then moves it into destPath via exec.RunPrivileged, for
// destinations under a root-owned directory the TUI's user can't write to
// directly. Safe only because installSteps run strictly sequentially (see
// launchStep/Update's stepDoneMsg handling) and destPath basenames never
// collide across concurrent calls; switch to os.CreateTemp if either
// changes. Exported: package main's kubevirt_bridge.go passes this to
// internal/kubevirt.
func DownloadToPrivilegedPath(url, destPath string, mode os.FileMode) error {
	tmpPath := filepath.Join(os.TempDir(), filepath.Base(destPath))
	if err := DownloadFile(url, tmpPath); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return err
	}
	// mkdir -p first: destPath's parent isn't guaranteed to exist (nothing
	// provisions it via Ignition - see server.bu), same as
	// internal/config.WritePrivileged.
	if out, err := exec.RunPrivileged("/usr/bin/mkdir", "-p", filepath.Dir(destPath)).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	if out, err := exec.RunPrivileged("/usr/bin/mv", tmpPath, destPath).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	return nil
}

// PollUntil emits a single "<msg>..." line (via wrap), then silently
// retries check (sleeping interval between attempts, up to attempts times)
// until it returns true. Exported: used directly by package main's
// stabilizer_settings_tui.go, and indirectly (via WaitForHelmInstallJob
// below) by internal/aileron and internal/stabilizer.
func PollUntil(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, msg string, attempts int, interval time.Duration, check func() bool) error {
	ch <- wrap(msg + "...")
	for i := 0; i < attempts; i++ {
		if check() {
			return nil
		}
		if err := exec.SleepStep(interval); err != nil {
			return err
		}
	}
	return fmt.Errorf("timed out %s", msg)
}

// WaitForHelmInstallJob polls (via PollUntil, 60 attempts 5s apart) until
// jobNamespace/jobName exists, then waits up to 600s for condition=complete
// - shared, byte-identically, by internal/aileron's ApplyAileron and
// internal/stabilizer's applyStabilizer (internal/manifests.RenderAndApply
// is the render/apply half both also share). componentLabel names the
// component for the progress messages.
//
// Lives here, not internal/manifests, because it needs PollUntil, and
// internal/manifests importing internal/k3s back would be a cycle
// (internal/k3s already imports internal/manifests).
func WaitForHelmInstallJob(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, kubectlBin, jobNamespace, jobName, componentLabel string) error {
	if err := PollUntil(ch, wrap, fmt.Sprintf("Waiting for the %s helm-install job", componentLabel), 60, 5*time.Second, func() bool {
		return exec.RunPrivileged(kubectlBin, "-n", jobNamespace, "get", jobName).Run() == nil
	}); err != nil {
		return err
	}
	ch <- wrap(fmt.Sprintf("Waiting for the %s helm-install job to complete...", componentLabel))
	return exec.RunStreamed(ch, wrap, kubectlBin, "-n", jobNamespace, "wait", "--for=condition=complete", jobName, "--timeout=600s")
}

// derivePodGateway returns the first usable address in podCIDR (its network
// address + 1), matching what the old prepare-k3s.sh derived by hand.
func derivePodGateway(podCIDR string) (string, error) {
	ip, _, err := net.ParseCIDR(podCIDR)
	if err != nil {
		return "", fmt.Errorf("invalid pod CIDR %q: %w", podCIDR, err)
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return "", fmt.Errorf("pod CIDR must be IPv4: %s", podCIDR)
	}
	if ip4[3] >= 255 {
		return "", fmt.Errorf("unable to derive pod gateway from pod CIDR: %s", podCIDR)
	}
	return net.IPv4(ip4[0], ip4[1], ip4[2], ip4[3]+1).String(), nil
}

// deriveClusterDNS returns svcCIDR's network address + 10 (k3s's
// convention for cluster-dns), via a real CIDR parse rather than
// render-k3s-config.sh's "must be exactly /16" string-splitting.
func deriveClusterDNS(svcCIDR string) (string, error) {
	ip, _, err := net.ParseCIDR(svcCIDR)
	if err != nil {
		return "", fmt.Errorf("invalid service CIDR %q: %w", svcCIDR, err)
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return "", fmt.Errorf("service CIDR must be IPv4: %s", svcCIDR)
	}
	if ip4[3] > 245 {
		return "", fmt.Errorf("unable to derive cluster DNS from service CIDR: %s", svcCIDR)
	}
	return net.IPv4(ip4[0], ip4[1], ip4[2], ip4[3]+10).String(), nil
}

const (
	// ClusterConfigPath is the file k3s reads at startup: the one
	// RenderK3sConfigStep writes, and the one an operator joining an existing
	// cluster places by hand. ConfigTemplatePath is the Ignition-provisioned
	// template RenderK3sConfigStep renders from (see server.bu).
	ClusterConfigPath  = "/etc/rancher/k3s/config.yaml"
	ConfigTemplatePath = "/etc/ruddervirt/k3s-config.yaml"
)

// Membership is how a node relates to a cluster, as declared by a k3s config
// file. Only these two keys matter here; k3s's many others are ignored.
//
// There is deliberately no equivalent in config.Config: a join token is a
// secret, and Config never holds one (see StabilizerConfig's doc comment).
// The k3s config file is also the only thing k3s itself consults, so reading
// it keeps "what this node will do" in exactly one place.
type Membership struct {
	// JoinServer is k3s's `server:` key - a non-empty value means this node
	// joins an existing cluster rather than bootstrapping its own.
	JoinServer string `yaml:"server"`
	// ClusterInit is k3s's `cluster-init:` key - bootstraps a joinable
	// (embedded-etcd) cluster instead of the default single-node SQLite
	// datastore. A cluster is only joinable if its first node set this.
	ClusterInit bool `yaml:"cluster-init"`
}

// Declared reports whether this Membership says anything about cluster
// membership at all. False for the stock template, whose server/cluster-init
// hints are commented out.
func (m Membership) Declared() bool { return m.JoinServer != "" || m.ClusterInit }

// ReadMembership parses path's k3s config for the membership keys. readFile
// is injected (same reasoning as RenderK3sConfigStep's write) so Step.Run
// callers can pass exec.ReadFilePrivileged while Step.Plan callers pass plain
// os.ReadFile. A missing file is not an error - it just means nothing is
// declared yet.
func ReadMembership(readFile func(path string) ([]byte, error), path string) (Membership, error) {
	data, err := readFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Membership{}, nil
		}
		return Membership{}, err
	}
	var m Membership
	// yaml.v3 ignores unknown keys by default, so the template's
	// __LOCAL_IP__ placeholders (plain scalars) parse fine and every other
	// k3s key is skipped.
	if err := yaml.Unmarshal(data, &m); err != nil {
		return Membership{}, fmt.Errorf("parsing %s: %w", path, err)
	}
	m.JoinServer = strings.TrimSpace(m.JoinServer)
	return m, nil
}

// NodeMembership reports the membership the next k3s start will use: what the
// live config declares, or - when it declares nothing - what the template
// RenderK3sConfigStep is about to render from declares. Any read/parse error
// is reported as "nothing declared", which is the status quo behaviour
// (bootstrap a new single-node cluster); callers that need to tell a
// corrupt/unreadable config apart from an absent one use ReadMembership.
func NodeMembership(readFile func(path string) ([]byte, error)) Membership {
	if m, err := ReadMembership(readFile, ClusterConfigPath); err == nil && m.Declared() {
		return m
	}
	m, err := ReadMembership(readFile, ConfigTemplatePath)
	if err != nil {
		return Membership{}
	}
	return m
}

// ConfigIsOperatorOwned reports whether the live k3s config is the
// operator's to manage rather than RenderK3sConfigStep's, plus a short reason
// for the progress log. True when the live config declares cluster membership
// that the template does not: rendering over it would drop the
// server:/token: (or cluster-init:) that makes the node a cluster member at
// all, which is the whole point of placing it by hand.
//
// An operator who instead declares membership by editing the *template* (the
// server.bu recipe's route for a first node) keeps normal rendering, so
// __LOCAL_IP__ substitution still follows e.g. a changed DHCP lease. The
// trade-off of the by-hand route is the mirror image: bind-address/
// advertise-address/node-ip/tls-san are then the operator's to keep correct,
// since nothing substitutes them any more.
func ConfigIsOperatorOwned(readFile func(path string) ([]byte, error)) (bool, string) {
	live, err := ReadMembership(readFile, ClusterConfigPath)
	if err != nil || !live.Declared() {
		return false, ""
	}
	if tmpl, err := ReadMembership(readFile, ConfigTemplatePath); err == nil && tmpl.Declared() {
		return false, ""
	}
	if live.JoinServer != "" {
		return true, fmt.Sprintf("server: is set (joining %s)", live.JoinServer)
	}
	return true, "cluster-init: is set"
}

// RenderK3sConfigStep is the Go port of the former
// scripts/render-k3s-config.sh: substitutes net's values into the
// /etc/ruddervirt/k3s-config.yaml template (see server.bu) and writes
// /etc/rancher/k3s/config.yaml, the file k3s reads at startup. Takes
// network.NetworkConfig rather than the full Config, since that's all it
// ever used.
//
// Bows out entirely when the live config declares cluster membership the
// template doesn't - see ConfigIsOperatorOwned.
func RenderK3sConfigStep(netCfg network.NetworkConfig, ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, readFile func(path string) ([]byte, error), write func(path string, data []byte) error) error {
	const templatePath = ConfigTemplatePath
	const outputPath = ClusterConfigPath

	// A config that can't be read or parsed must never be overwritten: the
	// most likely reason for either is that an operator wrote it by hand (a
	// sudo-placed mode-0600 file, or a typo in one), and rendering over it
	// would destroy the server:/token: that makes this node a cluster member.
	// Fail loudly instead - the plan preview warns about this before Apply
	// (see planConfigReadProblem, k3s_bridge.go).
	if _, err := ReadMembership(readFile, outputPath); err != nil {
		return fmt.Errorf("did not overwrite %s: %w. Fix or remove the file, then apply again", outputPath, err)
	}

	if operatorOwned, reason := ConfigIsOperatorOwned(readFile); operatorOwned {
		ch <- wrap(fmt.Sprintf("%s in %s - leaving the operator-provided config in place", reason, outputPath))
		return nil
	}

	data, err := readFile(templatePath)
	if err != nil {
		return err
	}

	clusterDNS, err := deriveClusterDNS(netCfg.SvcCIDR)
	if err != nil {
		return err
	}
	// bind-address/advertise-address/node-ip/tls-san all resolve to this,
	// so an unresolvable local IP must fail the step, not render blank.
	localIP, err := network.ResolveLocalIP(netCfg)
	if err != nil {
		return fmt.Errorf("resolving local IP for k3s config: %w", err)
	}

	rendered := string(data)
	rendered = strings.ReplaceAll(rendered, "__POD_CIDR__", netCfg.PodCIDR)
	rendered = strings.ReplaceAll(rendered, "__SVC_CIDR__", netCfg.SvcCIDR)
	rendered = strings.ReplaceAll(rendered, "__CLUSTER_DNS__", clusterDNS)
	rendered = strings.ReplaceAll(rendered, "__LOCAL_IP__", localIP)

	ch <- wrap(fmt.Sprintf("Writing %s...", outputPath))
	return write(outputPath, []byte(rendered))
}

type k8sNodeList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Status struct {
			Addresses []struct {
				Type    string `json:"type"`
				Address string `json:"address"`
			} `json:"addresses"`
		} `json:"status"`
	} `json:"items"`
}

// localNodeName is the name k3s registers this host under: its hostname,
// lowercased, which is what the kubelet does. Empty when the hostname can't
// be read, which callers treat as "can't identify this node" rather than as
// a match.
func localNodeName() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(h))
}

// masterNodes is the control-plane set kube-ovn needs: every node's name,
// every node's IPv4 InternalIP, and the label selector that found them.
type masterNodes struct {
	Names    []string
	IPs      []string
	Selector string
}

// includes reports whether name is one of these nodes, case-insensitively -
// k3s registers a node under its lowercased hostname, so a host whose
// /etc/hostname has any uppercase in it would otherwise never match itself.
func (m masterNodes) includes(name string) bool {
	if name == "" {
		return false
	}
	for _, n := range m.Names {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

// discoverMasterNodes returns the name and IPv4 InternalIP of every
// control-plane (or, failing that, master-labeled) node and the selector
// that found them. Only IPv4 is kept: kube-ovn.yaml pins networking.stack to
// IPv4, and a mixed-family KUBE_NODE_IPS list breaks ovs-ovn/ic-controller.
// The selector is also used to apply kube-ovn's required master label.
func discoverMasterNodes(kubectlBin string) (masterNodes, error) {
	for _, label := range []string{"node-role.kubernetes.io/control-plane", "node-role.kubernetes.io/master"} {
		out, err := exec.RunPrivileged(kubectlBin, "get", "nodes", "-l", label, "-o", "json").Output()
		if err != nil {
			continue
		}
		found, err := parseMasterNodes(out, label)
		if err != nil {
			continue
		}
		if len(found.IPs) > 0 {
			return found, nil
		}
	}
	return masterNodes{}, fmt.Errorf("no control-plane node IPs found")
}

// parseMasterNodes turns `kubectl get nodes -o json` output into a
// masterNodes. Split from discoverMasterNodes so the IPv4-only filter and
// the name extraction are testable without a cluster.
func parseMasterNodes(out []byte, selector string) (masterNodes, error) {
	var list k8sNodeList
	if err := json.Unmarshal(out, &list); err != nil {
		return masterNodes{}, err
	}
	found := masterNodes{Selector: selector}
	for _, item := range list.Items {
		for _, addr := range item.Status.Addresses {
			if addr.Type != "InternalIP" {
				continue
			}
			if ip := net.ParseIP(addr.Address); ip != nil && ip.To4() != nil {
				found.IPs = append(found.IPs, addr.Address)
				if item.Metadata.Name != "" {
					found.Names = append(found.Names, item.Metadata.Name)
				}
			}
		}
	}
	return found, nil
}

// applyKubeOvn renders manifests/kube-ovn.yaml's placeholders
// (__KUBE_OVN_VERSION__ comes from the Update screen's hand-curated
// supported-versions.yaml allowlist, same as KubeVirt/CDI, not a live
// fetch) and applies the resulting HelmChart object.
func applyKubeOvn(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(string, []byte) error, kubectlBin, version, podCIDR, podGateway, svcCIDR string, masterIPs []string) error {
	quoted := make([]string, len(masterIPs))
	for i, ip := range masterIPs {
		quoted[i] = fmt.Sprintf("%q", ip)
	}

	return manifests.RenderAndApply(ch, wrap, write, kubectlBin, "kube-ovn.yaml", "kube-ovn", []manifests.Placeholder{
		{Token: "__KUBE_OVN_VERSION__", Value: version},
		{Token: "__POD_CIDR__", Value: podCIDR},
		{Token: "__POD_GATEWAY__", Value: podGateway},
		{Token: "__SVC_CIDR__", Value: svcCIDR},
		{Token: "__MASTER_NODES__", Value: strings.Join(quoted, ", ")},
	})
}

// KubeOvnCoreWorkloads are kube-ovn-v2's load-bearing components: the
// dataplane (ovs-ovn), the CNI plugin (kube-ovn-cni), the K8s-to-OVN
// controller (kube-ovn-controller), and the OVN DB + northd (ovn-central).
// kube-ovn-pinger is a diagnostic side-car, deliberately not waited on.
// Waited on individually by kind/name: the chart's labels have no shared
// app.kubernetes.io/instance selector, and a namespace-wide wait would
// also catch helm-controller's bootstrap Job pod (which never reports
// Ready). Exported: status.go's home-screen service check ranges over this.
//
// Selector is each workload's own "app" pod label, which status.go needs
// because it asks a different question than waitForKubeOvnHealthy does -
// "is this up right now" rather than "did a rollout converge". See that
// caller for why the distinction matters after a reboot.
var KubeOvnCoreWorkloads = []struct{ Kind, Name, Selector string }{
	{"daemonset", "ovs-ovn", "ovs"},
	{"daemonset", "kube-ovn-cni", "kube-ovn-cni"},
	{"deployment", "kube-ovn-controller", "kube-ovn-controller"},
	{"deployment", "ovn-central", "ovn-central"},
}

// waitForKubeOvnHealthy blocks until kube-ovn's core workloads finish
// rolling out, so nothing depending on pod networking (storage, KubeVirt/
// CDI, Aileron - all applied in PrepareK3sStep after this) hits a half-up
// CNI.
func waitForKubeOvnHealthy(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, kubectlBin string) error {
	if err := PollUntil(ch, wrap, "Waiting for kube-ovn to be installed", 60, 5*time.Second, func() bool {
		return exec.RunPrivileged(kubectlBin, "-n", "kube-system", "get", "daemonset/ovs-ovn").Run() == nil
	}); err != nil {
		return err
	}

	for _, w := range KubeOvnCoreWorkloads {
		ch <- wrap(fmt.Sprintf("Waiting for %s/%s to become Ready...", w.Kind, w.Name))
		if err := exec.RunStreamed(ch, wrap, kubectlBin, "-n", "kube-system", "rollout", "status", w.Kind+"/"+w.Name, "--timeout=300s"); err != nil {
			return err
		}
	}
	return nil
}

// ApplyKubeOvnStep waits for the k3s API and a control-plane node, then
// applies and verifies kube-ovn as its own phase (rather than folded into
// PrepareK3sStep), so a broken CNI install fails loudly here, before
// PrepareK3sStep applies anything needing working pod networking.
// podCIDR/svcCIDR/kubeOvnVersion are already resolved (configured-or-
// default) - see package main's applyKubeOvnStep adapter.
func ApplyKubeOvnStep(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(string, []byte) error, podCIDR, svcCIDR, kubeOvnVersion string) error {
	const kubectlBin = "/usr/local/bin/kubectl"
	const kubeconfig = "/etc/rancher/k3s/k3s.yaml"

	if _, err := os.Stat(kubeconfig); err != nil {
		return fmt.Errorf("kubeconfig not found at %s: %w", kubeconfig, err)
	}

	if err := PollUntil(ch, wrap, "Waiting for k3s API to become ready", 60, 2*time.Second, func() bool {
		return exec.RunPrivileged(kubectlBin, "get", "--raw=/readyz").Run() == nil
	}); err != nil {
		return err
	}

	// Wait for THIS node to be registered as control-plane, not merely for
	// some node to be - the distinction is load-bearing on a node joining an
	// existing cluster. kube-ovn's ovn-central runs one OVN DB raft member
	// per entry in the chart's masterNodes value (it drives both the replica
	// count and NODE_IPS), and nodeSelector pins those replicas to
	// kube-ovn/role=master. A node that is labeled master but absent from
	// NODE_IPS is eligible to host an ovn-central replica that isn't a raft
	// member - a broken OVN database. The previous "any control-plane node"
	// poll returned as soon as it saw the node that was already there, so on
	// a join it could render masterNodes without the joining node and then
	// label it master anyway, producing exactly that state.
	//
	// On timeout, fall back to applying with whatever did register rather
	// than failing the install: a cluster whose CNI is applied for the
	// existing nodes is recoverable (re-apply once this node registers),
	// while a hard failure here leaves the node with no CNI at all. The
	// warning says which happened.
	var masters masterNodes
	selfName := localNodeName()
	if err := PollUntil(ch, wrap, "Waiting for this node to register as control-plane", 60, 1*time.Second, func() bool {
		found, err := discoverMasterNodes(kubectlBin)
		if err != nil {
			return false
		}
		masters = found
		return found.includes(selfName)
	}); err != nil {
		if len(masters.IPs) == 0 {
			return err
		}
		ch <- wrap(fmt.Sprintf(
			"WARNING: %q has not registered as a control-plane node yet - applying kube-ovn for the %d node(s) that have. Re-apply from any node once it appears in `kubectl get nodes` so it joins ovn-central.",
			selfName, len(masters.IPs)))
	}

	// Labels every control-plane node, this one included - kube-ovn's
	// ovn-central/kube-ovn-cni select on it, and k3s only applies a config
	// file's node-label at a node's FIRST registration, so a node that
	// joined without it in place never gets it any other way.
	ch <- wrap("Labeling kube-ovn master nodes...")
	if err := exec.RunStreamed(ch, wrap, kubectlBin, "label", "nodes", "-l", masters.Selector, "kube-ovn/role=master", "--overwrite"); err != nil {
		return err
	}

	podGateway, err := derivePodGateway(podCIDR)
	if err != nil {
		return err
	}

	ch <- wrap("Applying kube-ovn...")
	if err := applyKubeOvn(ch, wrap, write, kubectlBin, kubeOvnVersion, podCIDR, podGateway, svcCIDR, masters.IPs); err != nil {
		return err
	}

	return waitForKubeOvnHealthy(ch, wrap, kubectlBin)
}

// PrepareK3sStep is the Go port of the former scripts/prepare-k3s.sh: it
// applies the storage layer, waits for it to become ready, then applies the
// remaining solution manifests. kube-ovn itself is applied and verified
// healthy earlier, by ApplyKubeOvnStep.
//
// engine/aileronUIEnabled/aileronVersion/multusVersion/kubevirtVersion/
// cdiVersion are already resolved (configured-or-default).
// stabilizerPresent/applyAileronFn are injected (package main's
// stabilizerChartPresent/applyAileron, aileron_bridge.go) since this package
// has no access to package main - see package main's prepareK3sStep adapter.
func PrepareK3sStep(
	ch chan<- exec.StepMsg,
	wrap func(string) exec.StepMsg,
	write func(path string, data []byte) error,
	engine string,
	aileronUIEnabled bool,
	aileronVersion, multusVersion string,
	kubevirtVersion, cdiVersion string,
	stabilizerPresent func() bool,
	applyAileronFn func(ch chan<- exec.StepMsg, kubectlBin, version string, uiEnabled bool) error,
) error {
	const kubectlBin = "/usr/local/bin/kubectl"
	const kubeconfig = "/etc/rancher/k3s/k3s.yaml"

	if _, err := os.Stat(kubeconfig); err != nil {
		return fmt.Errorf("kubeconfig not found at %s: %w", kubeconfig, err)
	}

	// Captured before any KubeVirt CR (re)apply below, so the Aileron
	// restart trigger further down can tell "Aileron was already running
	// and might now be out of sync with the CR" apart from "Aileron is
	// about to be freshly installed this same run and will pick up the
	// current CR on its own first startup" - restarting in the latter case
	// would just be a pointless second ~30-90s rollout.
	aileronExistedBefore := exec.RunPrivileged(kubectlBin, "-n", "ruddervirt-system", "get", "deployment", "aileron").Run() == nil

	// The CSI VolumeSnapshot CRDs/controller are shared infrastructure -
	// every engine's VolumeSnapshotClass (applied below, after the engine
	// itself is ready) depends on them being present.
	if err := manifests.WriteManifestFile(ch, wrap, write, "snapshot-controller.yaml"); err != nil {
		return err
	}
	ch <- wrap("Applying snapshot-controller...")
	if err := exec.RunStreamed(ch, wrap, kubectlBin, "apply", "-f", "/etc/ruddervirt/manifests/snapshot-controller.yaml"); err != nil {
		return err
	}

	if err := applyStorageEngine(ch, wrap, write, kubectlBin, engine); err != nil {
		return err
	}

	snapshotClassManifest, err := storageSnapshotClassManifest(engine)
	if err != nil {
		return err
	}

	kubevirtCRChanged, err := applyKubeVirtCDIStep(ch, wrap, write, kubectlBin, kubevirtVersion, cdiVersion)
	if err != nil {
		return err
	}

	// openebs's StorageProfile override needs the StorageProfile CRD, but
	// unlike kubevirts.kubevirt.io/cdis.cdi.kubevirt.io above, it isn't in
	// cdi-operator.yaml's own bundle: it only registers once CDI's operand
	// actually rolls out, asynchronously, after this loop moves on.
	// `kubectl wait` on a nonexistent CRD fails immediately instead of
	// polling, so - same as applyRookCeph's cephclusters.ceph.rook.io CRD
	// below - poll for it to exist first, then wait on it.
	if engine == "openebs" {
		if err := PollUntil(ch, wrap, "Waiting for CRD storageprofiles.cdi.kubevirt.io", 60, 5*time.Second, func() bool {
			return exec.RunPrivileged(kubectlBin, "get", "crd", "storageprofiles.cdi.kubevirt.io").Run() == nil
		}); err != nil {
			return err
		}
		if err := exec.RunStreamed(ch, wrap, kubectlBin, "wait", "--for=condition=Established", "crd/storageprofiles.cdi.kubevirt.io", "--timeout=60s"); err != nil {
			return err
		}
		ch <- wrap("Applying openebs storage profile...")
		if err := exec.RunStreamed(ch, wrap, kubectlBin, "apply", "-f", "/etc/ruddervirt/manifests/openebs/base/storage-profile.yaml"); err != nil {
			return err
		}
	}

	// The rke2-multus chart applied below doesn't bundle the
	// NetworkAttachmentDefinition CRD (confirmed against the chart tarball:
	// no crds/ directory) - on real RKE2 it ships as a separate built-in
	// static manifest, but k3s has no equivalent, so ruddervirt-setup
	// applies it directly (see manifests/multus-crd.yaml for provenance).
	// Must be Established before applyAileronFn runs below, since Aileron's
	// chart applies its own NetworkAttachmentDefinition ("egress-external").
	const multusCRD = "network-attachment-definitions.k8s.cni.cncf.io"
	if err := manifests.WriteManifestFile(ch, wrap, write, "multus-crd.yaml"); err != nil {
		return err
	}
	ch <- wrap("Applying multus CRDs...")
	if err := exec.RunStreamed(ch, wrap, kubectlBin, "apply", "-f", "/etc/ruddervirt/manifests/multus-crd.yaml"); err != nil {
		return err
	}
	if err := exec.RunStreamed(ch, wrap, kubectlBin, "wait", "--for=condition=Established", "crd/"+multusCRD, "--timeout=60s"); err != nil {
		return err
	}

	ch <- wrap("Applying multus...")
	if err := multus.ApplyMultus(ch, wrap, write, kubectlBin, multusVersion); err != nil {
		return err
	}

	if err := exec.RunStreamed(ch, wrap, kubectlBin, "apply", "-f", "/etc/ruddervirt/manifests/"+snapshotClassManifest); err != nil {
		return err
	}

	// Defense-in-depth, same reasoning as internal/storage's own re-check:
	// the Settings/Update UI already refuses a new Aileron version once a
	// "stabilizer" HelmChart is present (see stabilizerLocked, config.go),
	// but that only guards the interactive picker. Without this check, a
	// hand-edited config would still re-apply ruddervirt-setup's own
	// "aileron" HelmChart, fighting stabilizer for ownership.
	if stabilizerPresent() {
		ch <- wrap("Stabilizer manages Aileron. Skipping this step.")
	} else {
		ch <- wrap("Applying aileron...")
		if err := applyAileronFn(ch, kubectlBin, aileronVersion, aileronUIEnabled); err != nil {
			return err
		}
	}

	if err := restartAileronIfNeeded(ch, wrap, kubectlBin, kubevirtCRChanged, aileronExistedBefore); err != nil {
		return err
	}

	if out, err := exec.RunPrivileged("/usr/bin/mkdir", "-p", "/var/lib/ruddervirt").CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	if out, err := exec.RunPrivileged("/usr/bin/touch", "/var/lib/ruddervirt/prepare-k3s.done").CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}

	return nil
}

// applyKubeVirtCDIStep applies the KubeVirt/CDI operators, CRDs, and custom
// resources to the cluster, skipping any component whose desired version was
// already applied (kubevirt.KubeVirtClusterApplySatisfied/
// CDIClusterApplySatisfied), and marking a component applied
// (kubevirt.MarkKubeVirtClusterApplied/MarkCDIClusterApplied) once its own
// apply succeeds. Returns whether the KubeVirt component specifically was
// (re)applied - only its CR carries Aileron's feature-gate patches, so a
// CDI-only change never needs the Aileron restart PrepareK3sStep triggers
// off this.
func applyKubeVirtCDIStep(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(path string, data []byte) error, kubectlBin, kubevirtVersion, cdiVersion string) (bool, error) {
	kubevirtCRChanged := false
	for _, component := range kubevirt.CDIInstallSpecs {
		var desiredVersion string
		var satisfied bool
		switch component.DisplayName {
		case "KubeVirt":
			desiredVersion = kubevirtVersion
			satisfied = kubevirt.KubeVirtClusterApplySatisfied(desiredVersion)
		case "CDI":
			desiredVersion = cdiVersion
			satisfied = kubevirt.CDIClusterApplySatisfied(desiredVersion)
		}
		if satisfied {
			ch <- wrap(fmt.Sprintf("%s %s already applied to the cluster - skipping", component.DisplayName, desiredVersion))
			continue
		}

		ch <- wrap(fmt.Sprintf("Applying %s operator and CRDs...", component.DisplayName))
		if err := exec.RunStreamed(ch, wrap, kubectlBin, "apply", "-f", "/etc/ruddervirt/manifests/"+component.OperatorManifest); err != nil {
			return kubevirtCRChanged, err
		}

		ch <- wrap(fmt.Sprintf("Waiting for CRD %s to become Established...", component.CRDName))
		if err := exec.RunStreamed(ch, wrap, kubectlBin, "wait", "--for=condition=Established", "crd/"+component.CRDName, "--timeout=300s"); err != nil {
			return kubevirtCRChanged, err
		}

		ch <- wrap(fmt.Sprintf("Applying %s custom resource...", component.DisplayName))
		if err := exec.RunStreamed(ch, wrap, kubectlBin, "apply", "-f", "/etc/ruddervirt/manifests/"+component.CustomResourceManifest); err != nil {
			return kubevirtCRChanged, err
		}

		switch component.DisplayName {
		case "KubeVirt":
			if err := kubevirt.MarkKubeVirtClusterApplied(write, desiredVersion); err != nil {
				return kubevirtCRChanged, err
			}
			kubevirtCRChanged = true
		case "CDI":
			if err := kubevirt.MarkCDIClusterApplied(write, desiredVersion); err != nil {
				return kubevirtCRChanged, err
			}
		}
	}
	return kubevirtCRChanged, nil
}

// restartAileronIfNeeded restarts Aileron's Deployment after the KubeVirt CR
// was actually reapplied to a cluster where Aileron was already running -
// Aileron only patches its required feature gates/emulated machines onto the
// KubeVirt CR once, at its own controller-manager startup, and has no
// watch/reconcile loop that would otherwise notice the CR changing
// underneath it. Skipped when the KubeVirt CR wasn't actually reapplied this
// run, or when Aileron wasn't running yet beforehand - a fresh install's own
// first startup (applyAileronFn, called by PrepareK3sStep just before this)
// already covers the current CR, so restarting it again would just be a
// second, pointless rollout.
func restartAileronIfNeeded(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, kubectlBin string, kubevirtCRChanged, aileronExistedBefore bool) error {
	if !kubevirtCRChanged || !aileronExistedBefore {
		return nil
	}
	ch <- wrap("Restarting aileron so it re-applies required KubeVirt feature gates...")
	return exec.RunStreamed(ch, wrap, kubectlBin, "-n", "ruddervirt-system", "rollout", "restart", "deployment/aileron")
}

// applyStorageEngine applies the kustomize overlay for engine and blocks
// until it's ready to provision volumes. Rook-Ceph gets its own wait
// (CephCluster's Ready condition, since Ceph's mons/OSDs come up in phases
// a generic "all pods ready" check wouldn't capture); Longhorn and OpenEBS
// share a simpler pattern: wait for their CSI driver to register, then for
// every pod in their namespace to be Ready.
func applyStorageEngine(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(string, []byte) error, kubectlBin, engine string) error {
	// Refresh on-disk manifests from the embedded copy before kubectl reads
	// them - see manifests.WriteStorageManifests's doc comment for why this,
	// not Ignition, keeps an already-provisioned host's engine upgradable.
	if err := manifests.WriteStorageManifests(ch, wrap, write, engine); err != nil {
		return err
	}
	// Rook-Ceph gets its own wait; Longhorn and OpenEBS share the generic
	// one, keyed off internal/storage.EngineProbes so the CSIDriver/namespace
	// this waits on and the ones storage.DetectClusterEngine reads back can
	// never drift apart.
	probe, ok := storage.EngineProbes[engine]
	if !ok {
		return fmt.Errorf("unknown storage engine %q", engine)
	}
	if engine == "rook-ceph" {
		return applyRookCeph(ch, wrap, kubectlBin)
	}
	return applyGenericStorageEngine(ch, wrap, kubectlBin, engine, probe.Namespace, probe.CSIDriver)
}

func applyRookCeph(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, kubectlBin string) error {
	ch <- wrap("Applying rook-ceph...")
	if err := exec.RunStreamed(ch, wrap, kubectlBin, "apply", "-k", "/etc/ruddervirt/manifests/rook-ceph/overlays/ruddervirt"); err != nil {
		return err
	}

	if err := PollUntil(ch, wrap, "Waiting for cephcluster CRD", 60, 5*time.Second, func() bool {
		return exec.RunPrivileged(kubectlBin, "get", "crd", "cephclusters.ceph.rook.io").Run() == nil
	}); err != nil {
		return err
	}

	if err := exec.RunStreamed(ch, wrap, kubectlBin, "wait", "--for=condition=Established", "crd/cephclusters.ceph.rook.io", "--timeout=300s"); err != nil {
		return err
	}

	if err := PollUntil(ch, wrap, "Waiting for cephcluster/rook-ceph", 60, 5*time.Second, func() bool {
		return exec.RunPrivileged(kubectlBin, "-n", "rook-ceph", "get", "cephcluster/rook-ceph").Run() == nil
	}); err != nil {
		return err
	}

	ch <- wrap("Waiting for cephcluster/rook-ceph to become Ready (this can take a while)...")
	return exec.RunStreamed(ch, wrap, kubectlBin, "-n", "rook-ceph", "wait", "--for=condition=Ready", "cephcluster/rook-ceph", "--timeout=1800s")
}

// applyGenericStorageEngine applies manifestDir's kustomize overlay, then
// waits for csiDriver to register and every pod in namespace to become
// Ready - the readiness pattern shared by Longhorn and OpenEBS.
func applyGenericStorageEngine(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, kubectlBin, manifestDir, namespace, csiDriver string) error {
	ch <- wrap(fmt.Sprintf("Applying %s...", manifestDir))
	if err := exec.RunStreamed(ch, wrap, kubectlBin, "apply", "-k", "/etc/ruddervirt/manifests/"+manifestDir+"/overlays/ruddervirt"); err != nil {
		return err
	}

	if err := PollUntil(ch, wrap, fmt.Sprintf("Waiting for %s CSI driver to register", manifestDir), 120, 5*time.Second, func() bool {
		return exec.RunPrivileged(kubectlBin, "get", "csidriver", csiDriver).Run() == nil
	}); err != nil {
		return err
	}

	ch <- wrap(fmt.Sprintf("Waiting for %s pods to become Ready (this can take a while)...", namespace))
	return exec.RunStreamed(ch, wrap, kubectlBin, "-n", namespace, "wait", "--for=condition=Ready", "pods", "--all", "--timeout=1800s")
}

// storageSnapshotClassManifest returns the engine-specific VolumeSnapshotClass
// manifest path (relative to /etc/ruddervirt/manifests), applied at the end
// of PrepareK3sStep alongside kubevirt/cdi/multus.
func storageSnapshotClassManifest(engine string) (string, error) {
	switch engine {
	case "rook-ceph":
		return "rook-ceph/snapshot-class.yaml", nil
	case "longhorn":
		return "longhorn/snapshot-class.yaml", nil
	case "openebs":
		return "openebs/snapshot-class.yaml", nil
	default:
		return "", fmt.Errorf("unknown storage engine %q", engine)
	}
}
