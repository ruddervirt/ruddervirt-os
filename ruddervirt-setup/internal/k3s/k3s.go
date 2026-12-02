// SPDX-License-Identifier: GPL-3.0-only

// Package k3s holds the k3s install and configuration logic. It also holds
// the steps after the CNI is healthy: storage, KubeVirt, and Aileron, after
// kube-ovn is ready.
//
// The exported functions take ch, wrap, and write as parameters.
// PrepareK3sStep also takes stabilizerPresent and applyAileronFn. This
// package cannot use package main, so callers give these values, like for
// internal/storage and internal/manifests. Package main has small adapters
// with the installStep{run, plan} shape (see k3s_bridge.go).
package k3s

import (
	"context"
	"encoding/json"
	"errors"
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
	"ruddervirt-setup/internal/components"
	"ruddervirt-setup/internal/exec"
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

// CompareK3sVersions returns a positive number if a > b, 0 if a == b, and a
// negative number if a < b. ok is false if a or b does not match the k3s tag
// format vMAJOR.MINOR.PATCH[-rcN]+k3sBUILD. A release candidate always sorts
// before its final release.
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

// FetchK3sVersions lists the k3s release tags from GitHub, newest first, for
// the version picker of the Settings screen.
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
		// Never offer k3s release candidates here.
		if p, ok := ParseK3sVersion(r.TagName); ok && p.hasRC {
			continue
		}
		versions = append(versions, r.TagName)
	}
	if len(versions) == 0 {
		return nil, fmt.Errorf("no k3s releases found")
	}

	// GitHub returns releases in order of publish date, so the parallel
	// minor branches of k3s are mixed. Sort newest first again, so the
	// picker has a clear order.
	sort.SliceStable(versions, func(i, j int) bool {
		cmp, ok := CompareK3sVersions(versions[i], versions[j])
		if !ok {
			return false
		}
		return cmp > 0
	})

	return versions, nil
}

// installedK3sVersionPattern gets the version token from the first line of
// `k3s --version`, for example "k3s version v1.34.5+k3s1 (abcdef12)".
var installedK3sVersionPattern = regexp.MustCompile(`k3s version (\S+)`)

// parseInstalledK3sVersionOutput gets the version token from the output of
// k3s --version and makes sure that it is valid. It is separate from
// InstalledK3sVersion, so unit tests do not need to run a command.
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

// InstalledK3sVersion reports the version of the k3s binary at
// /usr/local/bin/k3s, if there is one.
//
// It does not use RunPrivileged, on purpose. It can run before the operator
// confirms Apply, so it must never cause a sudo prompt, because a prompt
// conflicts with the raw terminal mode of bubbletea. ok is false if the
// binary is missing, does not run, times out, or gives output that does not
// parse. Callers treat that as "cannot confirm that it is already correct".
// It is exported, because hostnameLocked in hostname.go of package main uses
// it.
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

// InstallK3sStep downloads the configured k3s binary version and replaces
// /usr/local/bin/k3s. If that version is already installed, it does nothing
// (see InstalledK3sVersion). version is already resolved (the configured
// value or the default). See the installK3sStep adapter in package main.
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

	if err := downloadToPrivilegedPath(url, destPath, 0755); err != nil {
		return err
	}

	ch <- wrap(fmt.Sprintf("k3s %s installed successfully", version))
	return nil
}

// DownloadFile downloads url to destPath and replaces it. It is exported,
// because internal/selfupdate uses it for its download with a checksum.
//
// It runs under exec.StepContext, so an aborted pipeline stops the transfer.
// Callers download to a temporary path and move the file into place only on
// success. Thus an aborted download never leaves a partial binary.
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

// downloadToPrivilegedPath downloads url to a local temporary file, sets its
// mode to mode, and moves it to destPath with exec.RunPrivileged. It is for
// paths in a directory that root owns and that the user of the TUI cannot
// write to.
//
// It is safe only because the install steps run one after the other (see the
// stepDoneMsg handling in launchStep and Update), and the base names of
// destPath are never the same in parallel calls. If either of these changes,
// use os.CreateTemp.
func downloadToPrivilegedPath(url, destPath string, mode os.FileMode) error {
	tmpPath := filepath.Join(os.TempDir(), filepath.Base(destPath))
	if err := DownloadFile(url, tmpPath); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return err
	}
	// Run mkdir -p first, because the parent of destPath possibly does not
	// exist. Ignition does not create it (see server.bu).
	// internal/config.WritePrivileged does the same.
	if out, err := exec.RunPrivileged("/usr/bin/mkdir", "-p", filepath.Dir(destPath)).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	if out, err := exec.RunPrivileged("/usr/bin/mv", tmpPath, destPath).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	return nil
}

// PollUntil sends one "<msg>..." line through wrap. Then it calls check
// again and again, with interval between the tries and attempts tries at
// most, until check returns true. It shows no more output during the tries.
// It is exported, because stabilizer_settings_tui.go in package main uses it
// directly. internal/aileron and internal/stabilizer use it through
// WaitForHelmInstallJob below.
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

// WaitForHelmInstallJob polls with PollUntil (60 tries, 5 seconds apart)
// until jobNamespace/jobName exists. Then it waits up to 600 seconds for
// condition=complete. ApplyAileron in internal/aileron and applyStabilizer
// in internal/stabilizer use it with the same bytes. Both also use
// internal/manifests.RenderAndApply for the render and apply half.
// componentLabel names the component in the progress messages.
//
// It is here and not in internal/manifests, because it needs PollUntil.
// internal/k3s already imports internal/manifests, so an import in the other
// direction makes a cycle.
func WaitForHelmInstallJob(ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, kubectlBin, jobNamespace, jobName, componentLabel string) error {
	if err := PollUntil(ch, wrap, fmt.Sprintf("Waiting for the %s helm-install job", componentLabel), 60, 5*time.Second, func() bool {
		return exec.RunPrivileged(kubectlBin, "-n", jobNamespace, "get", jobName).Run() == nil
	}); err != nil {
		return err
	}
	ch <- wrap(fmt.Sprintf("Waiting for the %s helm-install job to complete...", componentLabel))
	return exec.RunStreamed(ch, wrap, kubectlBin, "-n", jobNamespace, "wait", "--for=condition=complete", jobName, "--timeout=600s")
}

// derivePodGateway returns the first usable address in podCIDR, which is its
// network address + 1.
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

// deriveClusterDNS returns the network address of svcCIDR + 10, which is the
// k3s convention for cluster-dns. It parses the CIDR, so it works for any
// prefix length, not only /16.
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
	// ClusterConfigPath is the file that k3s reads at startup.
	// RenderK3sConfigStep writes it, and an operator who joins an existing
	// cluster puts it there manually. ConfigTemplatePath is the template
	// that Ignition writes and that RenderK3sConfigStep renders from (see
	// server.bu).
	ClusterConfigPath  = "/etc/rancher/k3s/config.yaml"
	ConfigTemplatePath = "/etc/ruddervirt/k3s-config.yaml"
)

// Membership is the relation of a node to a cluster, as a k3s configuration
// file declares it. Only these two keys are important here. The code ignores
// the many other keys of k3s.
//
// config.Config has no field like this, on purpose. A join token is a
// secret, and Config never holds a secret (see the doc comment of
// StabilizerConfig). The k3s configuration file is also the only file that
// k3s reads. Thus "what this node will do" is in one place only.
type Membership struct {
	// JoinServer is the `server:` key of k3s. A value that is not empty
	// means that this node joins an existing cluster and does not start its
	// own.
	JoinServer string `yaml:"server"`
	// ClusterInit is the `cluster-init:` key of k3s. It starts a cluster
	// with embedded etcd, which other nodes can join, and not the default
	// single-node SQLite datastore. Other nodes can join a cluster only if
	// its first node set this key.
	ClusterInit bool `yaml:"cluster-init"`
}

// Declared reports whether this Membership declares anything about cluster
// membership. It is false for the default template, because its server and
// cluster-init lines are comments.
func (m Membership) Declared() bool { return m.JoinServer != "" || m.ClusterInit }

// ReadMembership reads the membership keys from the k3s configuration file
// at path. readFile comes from the caller, for the same reason as the write
// of RenderK3sConfigStep. Step.Run callers give exec.ReadFilePrivileged, and
// Step.Plan callers give plain os.ReadFile. A missing file is not an error.
// It means that nothing is declared yet.
func ReadMembership(readFile func(path string) ([]byte, error), path string) (Membership, error) {
	data, err := readFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Membership{}, nil
		}
		return Membership{}, err
	}
	var m Membership
	// yaml.v3 ignores unknown keys by default. Thus the __LOCAL_IP__
	// placeholders of the template (plain scalars) parse with no problem,
	// and the code skips all other k3s keys.
	if err := yaml.Unmarshal(data, &m); err != nil {
		return Membership{}, fmt.Errorf("parsing %s: %w", path, err)
	}
	m.JoinServer = strings.TrimSpace(m.JoinServer)
	return m, nil
}

// NodeMembership reports the membership that the next k3s start uses. That
// is what the live configuration declares. If the live configuration
// declares nothing, it is what the template declares, which
// RenderK3sConfigStep renders from next.
//
// Any read or parse error counts as "nothing declared", which is the current
// behavior (start a new single-node cluster). A caller that must tell a
// damaged or unreadable configuration apart from a missing one uses
// ReadMembership.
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

// ConfigIsOperatorOwned reports whether the operator manages the live k3s
// configuration, and not RenderK3sConfigStep. It also returns a short reason
// for the progress log. It is true when the live configuration declares a
// cluster membership that the template does not. A render over that file
// removes the server: and token: lines (or cluster-init:) that make the node
// a cluster member. That is the reason that the operator put the file there
// manually.
//
// An operator can also declare membership in the template (the server.bu
// method for a first node). Then the usual render continues, so the
// __LOCAL_IP__ value follows a changed DHCP lease, for example. The manual
// method has the opposite cost. With it, the operator must keep
// bind-address, advertise-address, node-ip, and tls-san correct, because
// nothing replaces them.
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

// RenderK3sConfigStep puts the values of net into the
// /etc/ruddervirt/k3s-config.yaml template (see server.bu). Then it writes
// /etc/rancher/k3s/config.yaml, the file that k3s reads at startup. It takes
// network.NetworkConfig and not the full Config, because it uses only the
// network values.
//
// If the live configuration declares a cluster membership that the template
// does not, it does nothing. See ConfigIsOperatorOwned.
func RenderK3sConfigStep(netCfg network.NetworkConfig, ch chan<- exec.StepMsg, wrap func(line string) exec.StepMsg, readFile func(path string) ([]byte, error), write func(path string, data []byte) error) error {
	const templatePath = ConfigTemplatePath
	const outputPath = ClusterConfigPath

	// Never overwrite a configuration that cannot be read or parsed. The
	// most probable reason for both is that an operator wrote it manually: a
	// file with mode 0600 from sudo, or a file with a typing error. A render
	// over it removes the server: and token: lines that make this node a
	// cluster member. Fail with an error. The plan preview shows a warning
	// about this before Apply (see planConfigReadProblem in k3s_bridge.go).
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
	// bind-address, advertise-address, node-ip, and tls-san all use this
	// value. Thus, if the local IP is not known, the step must fail and not
	// render empty values.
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

// localNodeName is the name that k3s registers this host with: its hostname
// in lowercase, like the kubelet uses. It is empty when the hostname cannot
// be read. Callers treat that as "cannot identify this node", not as a
// match.
func localNodeName() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(h))
}

// masterNodes is the control-plane set that kube-ovn needs: the name of each
// node, the IPv4 InternalIP of each node, and the label selector that found
// them.
type masterNodes struct {
	Names    []string
	IPs      []string
	Selector string
}

// includes reports whether name is one of these nodes, with no difference
// between uppercase and lowercase. k3s registers a node with its hostname in
// lowercase. Without this, a host with an uppercase letter in /etc/hostname
// never matches itself.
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

// discoverMasterNodes returns the name and the IPv4 InternalIP of each
// control-plane node, and the selector that found them. If there is no
// control-plane node, it uses the nodes with the master label. It keeps only
// IPv4, because kube-ovn.yaml sets networking.stack to IPv4, and a
// KUBE_NODE_IPS list with mixed address families breaks ovs-ovn and
// ic-controller. The caller also uses the selector to apply the master label
// that kube-ovn requires.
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

// parseMasterNodes changes the output of `kubectl get nodes -o json` into a
// masterNodes value. It is separate from discoverMasterNodes, so tests can
// test the IPv4 filter and the name extraction with no cluster.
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

// applyKubeOvn puts values into the placeholders of manifests/kube-ovn.yaml
// and creates the HelmChart object that results with kubectl create. It runs
// only on a fresh install. If the HelmChart already exists, it returns
// manifests.ErrAlreadyExists and changes nothing. __KUBE_OVN_VERSION__ is a listed version of the stabilizer
// catalog (internal/components/stabilizer-components.json), which the
// Update screen pickers also offer, like Multus, KubeVirt, and CDI. It is
// not downloaded.
func applyKubeOvn(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(string, []byte) error, kubectlBin, version, podCIDR, podGateway, svcCIDR string) error {
	return manifests.RenderAndCreate(ch, wrap, write, kubectlBin, "kube-ovn.yaml", "kube-ovn", []manifests.Placeholder{
		{Token: "__KUBE_OVN_VERSION__", Value: version},
		{Token: "__POD_CIDR__", Value: podCIDR},
		{Token: "__POD_GATEWAY__", Value: podGateway},
		{Token: "__SVC_CIDR__", Value: svcCIDR},
	})
}

// applyKubeOvnConfig applies manifests/kube-ovn-config.yaml, the
// HelmChartConfig that holds the masterNodes value of kube-ovn. Only
// ruddervirt-setup writes that object, so this is a full apply.
func applyKubeOvnConfig(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(string, []byte) error, kubectlBin string, masterIPs []string) error {
	quoted := make([]string, len(masterIPs))
	for i, ip := range masterIPs {
		quoted[i] = fmt.Sprintf("%q", ip)
	}
	return manifests.RenderAndApply(ch, wrap, write, kubectlBin, "kube-ovn-config.yaml", "kube-ovn-config", []manifests.Placeholder{
		{Token: "__MASTER_NODES__", Value: strings.Join(quoted, ", ")},
	})
}

// KubeOvnCoreWorkloads are the components of kube-ovn-v2 that the network
// needs: the dataplane (ovs-ovn), the CNI plugin (kube-ovn-cni), the
// controller from Kubernetes to OVN (kube-ovn-controller), and the OVN
// database and northd (ovn-central). kube-ovn-pinger is a diagnostic
// side-car, and the code does not wait for it, on purpose.
//
// The code waits for each workload separately, by kind and name. The labels
// of the chart have no shared app.kubernetes.io/instance selector. A wait
// for the full namespace also includes the bootstrap Job pod of
// helm-controller, which never reports Ready. It is exported, because the
// service check of the home screen in status.go uses it.
//
// Selector is the "app" pod label of each workload. status.go needs it,
// because it asks a different question than waitForKubeOvnHealthy: "is this
// up now", not "did a rollout finish". See that caller for why the
// difference is important after a reboot.
var KubeOvnCoreWorkloads = []struct{ Kind, Name, Selector string }{
	{"daemonset", "ovs-ovn", "ovs"},
	{"daemonset", "kube-ovn-cni", "kube-ovn-cni"},
	{"deployment", "kube-ovn-controller", "kube-ovn-controller"},
	{"deployment", "ovn-central", "ovn-central"},
}

// waitForKubeOvnHealthy blocks until the rollout of the kube-ovn core
// workloads is complete. Thus nothing that needs the pod network gets a CNI
// that is only partly up. This includes storage, KubeVirt, CDI, and Aileron,
// which PrepareK3sStep applies after this.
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

// ApplyKubeOvnStep waits for the k3s API and a control-plane node. Then it
// creates kube-ovn (fresh install) or patches its spec.version (existing
// HelmChart), and makes sure that it is healthy, as its own phase and not as
// part of PrepareK3sStep. Thus a broken CNI install fails here with
// an error, before PrepareK3sStep applies anything that needs a working pod
// network. podCIDR, svcCIDR, and kubeOvnVersion are already resolved (the
// configured value or the default). See the applyKubeOvnStep adapter in
// package main.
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

	// Wait until this node is registered as control-plane. It is not
	// sufficient that any node is registered. The difference is important on
	// a node that joins an existing cluster.
	//
	// ovn-central of kube-ovn runs one OVN database raft member for each
	// entry in the masterNodes value of the chart. That value sets the
	// replica count and NODE_IPS. nodeSelector puts those replicas on nodes
	// with kube-ovn/role=master. A node with the master label that is not in
	// NODE_IPS can get an ovn-central replica that is not a raft member. The
	// OVN database is then broken. The earlier poll for "any control-plane
	// node" returned when it found the node that already existed. Thus, on a
	// join, it could render masterNodes without the joining node, and then
	// label that node master. That made exactly the broken state.
	//
	// On a timeout, apply with the nodes that registered, and do not fail
	// the install. A cluster with the CNI applied for the existing nodes can
	// recover: apply again after this node registers. A failure here leaves
	// the node with no CNI. The warning tells which case occurred.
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

	kubeOvn := components.MustGet(components.KubeOVN)
	state, err := components.LoadHelmChart(componentKubectl, kubeOvn)
	if err != nil {
		return err
	}
	if state.Exists {
		return upgradeExistingKubeOvn(ch, wrap, write, kubectlBin, state, masters, kubeOvnVersion)
	}

	return installKubeOvn(ch, wrap, write, kubectlBin, masters, kubeOvnVersion, podCIDR, svcCIDR)
}

// installKubeOvn is the fresh install of kube-ovn: no kube-ovn HelmChart
// exists yet. It labels the masters, applies the masterNodes HelmChartConfig
// and then the full HelmChart, waits until kube-ovn is healthy, and creates
// the kube-ovn-crds HelmChart.
func installKubeOvn(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(string, []byte) error, kubectlBin string, masters masterNodes, kubeOvnVersion, podCIDR, svcCIDR string) error {
	kubeOvn := components.MustGet(components.KubeOVN)
	target, ok := kubeOvn.Canonical(kubeOvnVersion)
	if !ok {
		return fmt.Errorf("kube-ovn %q is not a listed version; listed: %v", kubeOvnVersion, kubeOvn.VersionStrings())
	}
	if err := labelKubeOvnMasters(ch, wrap, kubectlBin, masters); err != nil {
		return err
	}
	podGateway, err := derivePodGateway(podCIDR)
	if err != nil {
		return err
	}
	// The HelmChartConfig first, so the first install already renders
	// masterNodes. helm-controller waits for the HelmChart.
	ch <- wrap("Applying kube-ovn masterNodes...")
	if err := applyKubeOvnConfig(ch, wrap, write, kubectlBin, masters.IPs); err != nil {
		return err
	}
	ch <- wrap("Applying kube-ovn...")
	if err := applyKubeOvn(ch, wrap, write, kubectlBin, target, podCIDR, podGateway, svcCIDR); err != nil {
		if !errors.Is(err, manifests.ErrAlreadyExists) {
			return err
		}
		// Another node or writer created it after the read. Handle it as
		// an existing HelmChart, and never write over it.
		ch <- wrap("The kube-ovn HelmChart was created by someone else in the meantime. Using it.")
		state, err := components.LoadHelmChart(componentKubectl, components.MustGet(components.KubeOVN))
		if err != nil {
			return err
		}
		return upgradeExistingKubeOvn(ch, wrap, write, kubectlBin, state, masters, kubeOvnVersion)
	}
	if err := waitForKubeOvnHealthy(ch, wrap, kubectlBin); err != nil {
		return err
	}
	return createKubeOvnCRDs(ch, wrap, write, kubectlBin, target)
}

// labelKubeOvnMasters labels each control-plane node, also this node.
// ovn-central and kube-ovn-cni of kube-ovn select on the label. k3s applies
// the node-label of a configuration file only at the first registration of a
// node. Thus a node that joined without that line never gets the label in
// another way.
func labelKubeOvnMasters(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, kubectlBin string, masters masterNodes) error {
	ch <- wrap("Labeling kube-ovn master nodes...")
	return exec.RunStreamed(ch, wrap, kubectlBin, "label", "nodes", "-l", masters.Selector, "kube-ovn/role=master", "--overwrite")
}

// upgradeExistingKubeOvn handles a kube-ovn HelmChart that is already on the
// cluster. It never applies the manifest again and never rewrites
// valuesContent, because stabilizer changes the same HelmChart.
//
// First it makes masterNodes match the control-plane nodes, for a node that
// joined (syncKubeOvnMasterNodes). Thus a version upgrade after it renders
// the right ovn-central replica count.
//
// Then it makes sure that the kube-ovn-crds HelmChart exists. A box that an
// older ruddervirt-setup installed has none, and neither has a fresh install
// that stopped before createKubeOvnCRDs or ran on a k3s without
// spec.forceConflicts. The chart is created at the live kube-ovn release, so
// no CRD changes. If it still does not exist, kube-ovn stays at its live
// version with a warning, and the step does not fail: a node that joins
// must not stop on it.
//
// Then it patches spec.version only, kube-ovn-crds first.
func upgradeExistingKubeOvn(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(string, []byte) error, kubectlBin string, state components.HelmChartState, masters masterNodes, desired string) error {
	if err := syncKubeOvnMasterNodes(ch, wrap, write, kubectlBin, state, masters); err != nil {
		return err
	}

	kubeOvn := components.MustGet(components.KubeOVN)
	crds := components.MustGet(components.KubeOVNCRDs)
	crdsState, err := components.LoadHelmChart(componentKubectl, crds)
	if err != nil {
		return err
	}
	if !crdsState.Exists {
		if _, ok := crds.Canonical(state.Version); !ok {
			ch <- wrap(fmt.Sprintf("WARNING: kube-ovn-crds has no HelmChart, and no listed kube-ovn-crds version matches the live kube-ovn %s, so it was not created.", state.Version))
		} else {
			if err := createKubeOvnCRDs(ch, wrap, write, kubectlBin, state.Version); err != nil {
				return err
			}
			if crdsState, err = components.LoadHelmChart(componentKubectl, crds); err != nil {
				return err
			}
		}
	}

	if cmp, ok := components.CompareVersions(desired, state.Version); ok && cmp > 0 {
		if !crdsState.Exists {
			ch <- wrap(fmt.Sprintf("WARNING: kube-ovn stays at %s, not %s: kube-ovn-crds has no HelmChart, so the CRDs of %s cannot be upgraded first.", state.Version, desired, desired))
			return nil
		}
		// helm never upgrades the crds/ of kube-ovn-v2, so move the
		// kube-ovn-crds chart to the same release first.
		if crdsTarget, ok := crds.Canonical(desired); ok {
			if _, err := ensureComponentVersion(ch, wrap, crds, crdsTarget, nil); err != nil {
				return err
			}
		}
	}

	res, err := ensureComponentVersion(ch, wrap, kubeOvn, desired, nil)
	if err != nil {
		return err
	}
	if res == componentPatched {
		return waitForKubeOvnHealthy(ch, wrap, kubectlBin)
	}
	return nil
}

// syncKubeOvnMasterNodes compares the effective masterNodes of kube-ovn with
// the control-plane nodes. The effective list is the one in the
// HelmChartConfig, or, on a box with no HelmChartConfig yet, the one in the
// HelmChart valuesContent.
//
//   - The same nodes: label them kube-ovn/role=master and write nothing.
//     Thus a box installed before the HelmChartConfig existed gets no new
//     object and no helm job.
//   - Other nodes: after the guards (failurePolicy abort, no install job
//     running, kube-ovn healthy), label the nodes, apply the HelmChartConfig,
//     and wait for the new install job and the rollout.
//
// The label comes immediately before the HelmChartConfig, because a labeled
// node that is not in NODE_IPS can get an ovn-central replica that is not a
// raft member.
func syncKubeOvnMasterNodes(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(string, []byte) error, kubectlBin string, state components.HelmChartState, masters masterNodes) error {
	effective, ok, err := kubeOvnConfigMasterNodes()
	if err != nil {
		return err
	}
	if !ok {
		effective, ok = liveMasterNodes(state.ValuesContent)
	}
	if ok && sameNodeSet(effective, masters.IPs) {
		return labelKubeOvnMasters(ch, wrap, kubectlBin, masters)
	}

	ch <- wrap(fmt.Sprintf("kube-ovn masterNodes are %v, but the control-plane nodes are %v. Updating the kube-ovn HelmChartConfig...", effective, masters.IPs))
	if state.FailurePolicy != "abort" {
		return fmt.Errorf("the kube-ovn HelmChart has failurePolicy %q, not abort. ruddervirt-setup does not start a kube-ovn upgrade on it", state.FailurePolicy)
	}
	waitForNoActiveInstallJobs(ch, wrap)
	jobs, err := components.ListInstallJobs(componentKubectl)
	if err != nil {
		return err
	}
	if len(jobs.Running) > 0 {
		return fmt.Errorf("an install job is running (%s). Wait until it finishes, then apply again so this node joins ovn-central", strings.Join(jobs.Running, ", "))
	}
	kubeOvn := components.MustGet(components.KubeOVN)
	if jobs.IsStuck(kubeOvn) {
		return kubeOvn.FailedReleaseError()
	}
	if err := waitForKubeOvnHealthy(ch, wrap, kubectlBin); err != nil {
		return err
	}
	if err := labelKubeOvnMasters(ch, wrap, kubectlBin, masters); err != nil {
		return err
	}
	// When the live masterNodes cannot be read, the applied config can be
	// the same as the live one. helm-controller then starts no new Job, so
	// applyAndWaitForJob does not wait for one.
	if err := applyAndWaitForJob(ch, wrap, "helmchartconfig.helm.cattle.io", "kube-ovn", kubeOvn.JobName(), func() error {
		return applyKubeOvnConfig(ch, wrap, write, kubectlBin, masters.IPs)
	}, nil); err != nil {
		return err
	}
	return waitForKubeOvnHealthy(ch, wrap, kubectlBin)
}

// createKubeOvnCRDs creates the kube-ovn-crds HelmChart at the release of
// kube-ovn: on a fresh install, and in upgradeExistingKubeOvn on a box that
// has no kube-ovn-crds HelmChart yet. The CRDs already exist from the crds/ of
// kube-ovn-v2, so the chart takes them over and changes no CRD. The install
// needs spec.forceConflicts. If this k3s does not have that field, the step
// skips the chart with a warning, because the install would fail.
func createKubeOvnCRDs(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(string, []byte) error, kubectlBin, kubeOvnVersion string) error {
	crds := components.MustGet(components.KubeOVNCRDs)
	target, ok := crds.Canonical(kubeOvnVersion)
	if !ok {
		return fmt.Errorf("kube-ovn-crds has no listed version for kube-ovn %s; listed: %v", kubeOvnVersion, crds.VersionStrings())
	}
	if !helmChartCRDHasForceConflicts() {
		ch <- wrap("WARNING: the HelmChart CRD of this k3s has no spec.forceConflicts, so the kube-ovn-crds HelmChart was not created, and kube-ovn cannot be upgraded. Upgrade k3s, then apply again.")
		return nil
	}
	_, err := ensureComponentVersion(ch, wrap, crds, target, func(version string) error {
		ch <- wrap("Applying kube-ovn-crds...")
		if err := manifests.RenderAndCreate(ch, wrap, write, kubectlBin, "kube-ovn-crds-helmchart.yaml", "kube-ovn-crds", []manifests.Placeholder{
			{Token: "__KUBE_OVN_CRDS_VERSION__", Value: version},
		}); err != nil {
			return err
		}
		return waitForRelease(ch, wrap, crds, version)
	})
	return err
}

// PrepareK3sStep applies the storage layer, waits until it is ready, and
// then applies the other solution manifests. ApplyKubeOvnStep applies
// kube-ovn earlier and makes sure that it is healthy.
//
// engine, aileronUIEnabled, aileronVersion, multusVersion, kubevirtVersion,
// and cdiVersion are already resolved (the configured value or the default).
// stabilizerPresent and applyAileronFn come from the caller
// (stabilizerChartPresent and applyAileron in aileron_bridge.go of package
// main), because this package cannot use package main. See the
// prepareK3sStep adapter in package main.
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

	// The CSI VolumeSnapshot CRDs and controller are shared infrastructure.
	// The VolumeSnapshotClass of each engine needs them. That class is
	// applied below, after the engine is ready.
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

	// The StorageClass (openebs only) and the VolumeSnapshotClass of the
	// engine. The snapshot-controller HelmChart above owns the
	// VolumeSnapshotClass CRD, and the engine is ready now.
	if err := applyRuddervirtStorage(ch, wrap, write, kubectlBin, engine, false); err != nil {
		return err
	}

	if err := applyKubeVirtCDIStep(ch, wrap, write, kubectlBin, kubevirtVersion, cdiVersion); err != nil {
		return err
	}

	// The StorageProfile override of openebs needs the StorageProfile CRD.
	// That CRD is not in the CDI chart, like cdis.cdi.kubevirt.io. The CDI
	// operator registers it only after the CDI operand rolls out,
	// asynchronously, after the helm-install Job of CDI completes. `kubectl
	// wait` on a CRD that does not exist fails immediately and does not
	// poll. Thus poll until the CRD exists, then wait on it. applyRookCeph
	// does the same for the cephclusters.ceph.rook.io CRD.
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
		if err := applyRuddervirtStorage(ch, wrap, write, kubectlBin, engine, true); err != nil {
			return err
		}
	}

	// The rke2-multus chart below does not include the
	// NetworkAttachmentDefinition CRD. On real RKE2, the CRD comes from the
	// separate built-in rke2-multus-crd chart, but k3s has nothing like it.
	// Thus ruddervirt-setup creates that chart as the multus-crd HelmChart
	// (manifests/multus-crd-helmchart.yaml). The CRD must be Established
	// before multus and before applyAileronFn below, because the Aileron
	// chart applies its own NetworkAttachmentDefinition ("egress-external").
	if err := applyMultusCRD(ch, wrap, write, kubectlBin, multusVersion); err != nil {
		return err
	}

	if err := applyMultusStep(ch, wrap, write, kubectlBin, multusVersion); err != nil {
		return err
	}

	// This is a second check, for the same reason as the check in
	// internal/storage. The Settings and Update UI already blocks a new
	// Aileron version when a "stabilizer" HelmChart exists (see
	// stabilizerLocked in config.go). But that protects only the interactive
	// picker. Without this check, a configuration file that a person edited
	// manually can still apply the "aileron" HelmChart of ruddervirt-setup
	// again. That HelmChart then conflicts with stabilizer for ownership.
	if stabilizerPresent() {
		ch <- wrap("Stabilizer manages Aileron. Skipping this step.")
	} else {
		ch <- wrap("Applying aileron...")
		if err := applyAileronFn(ch, kubectlBin, aileronVersion, aileronUIEnabled); err != nil {
			return err
		}
	}

	if out, err := exec.RunPrivileged("/usr/bin/mkdir", "-p", "/var/lib/ruddervirt").CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	if out, err := exec.RunPrivileged("/usr/bin/touch", "/var/lib/ruddervirt/prepare-k3s.done").CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}

	return nil
}

// kubevirtCDICharts are the HelmChart files of KubeVirt and CDI, in install
// order. The charts come from github.com/ruddervirt/helmcharts. Name is the
// HelmChart name, which is also the Helm release name and the name of the
// helm-install Job.
var kubevirtCDICharts = []struct {
	DisplayName string
	Name        string
	Manifest    string
	Token       string
}{
	{"KubeVirt", "kubevirt", "kubevirt-helmchart.yaml", "__KUBEVIRT_VERSION__"},
	{"CDI", "cdi", "cdi-helmchart.yaml", "__CDI_VERSION__"},
}

// applyKubeVirtCDIStep makes KubeVirt and CDI run the configured versions,
// KubeVirt first. For each one:
//
//   - No HelmChart and no operator: a fresh install. Apply the full
//     HelmChart manifest and wait for its helm-install Job.
//   - No HelmChart, but the operator runs: an older ruddervirt-setup
//     installed it with kubectl apply. Leave it alone, because stabilizer
//     adopts it. Never apply upstream manifests over it.
//   - A HelmChart: patch spec.version only (ensureComponentVersion).
//
// The charts do not render the KubeVirt featureGates, and Helm leaves
// fields alone that it does not render. Thus the gates that Aileron patched
// into the CR stay, and Aileron needs no restart after a KubeVirt upgrade.
func applyKubeVirtCDIStep(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(path string, data []byte) error, kubectlBin, kubevirtVersion, cdiVersion string) error {
	for _, kc := range kubevirtCDICharts {
		version := kubevirtVersion
		if kc.Name == "cdi" {
			version = cdiVersion
		}
		comp := components.MustGet(kc.Name)
		state, err := components.LoadHelmChart(componentKubectl, comp)
		if err != nil {
			return err
		}
		if !state.Exists {
			kubectlApplied, err := operatorInstalledWithoutChart(comp)
			if err != nil {
				return err
			}
			if kubectlApplied {
				ch <- wrap(fmt.Sprintf("%s was installed with kubectl apply and has no HelmChart: %s. Not changed.", kc.DisplayName, components.AwaitingAdoptionMessage))
				continue
			}
		}
		if _, err := ensureComponentVersion(ch, wrap, comp, version, func(target string) error {
			ch <- wrap(fmt.Sprintf("Applying %s %s...", kc.DisplayName, target))
			if err := manifests.RenderAndCreate(ch, wrap, write, kubectlBin, kc.Manifest, kc.Name+"-helmchart", []manifests.Placeholder{
				{Token: kc.Token, Value: target},
			}); err != nil {
				return err
			}
			return WaitForHelmInstallJob(ch, wrap, kubectlBin, "kube-system", "job/helm-install-"+kc.Name, kc.DisplayName)
		}); err != nil {
			return err
		}
	}
	return nil
}

// applyMultusStep creates the multus HelmChart on a fresh install, or
// patches its spec.version. The catalog lists only the plain rke2-multus
// line, so Canonical never returns a "+v" version.
//
// A box on the "+v" packaging (for example 4.3.204+v1.3436) moves to the
// plain chart. That chart does not render the NetworkAttachmentDefinition
// CRD, so the CRD leaves the multus release. Helm does not delete it,
// because the "+v" chart sets helm.sh/resource-policy: keep on it
// (templates/customResourceDefinition.yaml of rke2-multus 4.3.204+v1.3436).
// applyMultusCRD runs first, so the multus-crd release owns it by then.
func applyMultusStep(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(path string, data []byte) error, kubectlBin, version string) error {
	_, err := ensureComponentVersion(ch, wrap, components.MustGet(components.Multus), version, func(target string) error {
		ch <- wrap("Applying multus...")
		return multus.ApplyMultus(ch, wrap, write, kubectlBin, target)
	})
	return err
}

// multusCRDName is the NetworkAttachmentDefinition CRD that the multus-crd
// HelmChart installs.
const multusCRDName = "network-attachment-definitions.k8s.cni.cncf.io"

// applyMultusCRD makes the multus-crd HelmChart run the release of
// multusVersion (the catalog target when multus-crd lists no such release),
// and waits until the NetworkAttachmentDefinition CRD is Established. It
// uses the multus-crd entry of the stabilizer catalog.
//
//   - A HelmChart: patch spec.version only, and never downgrade
//     (ensureComponentVersion).
//   - No HelmChart and no multus HelmChart (a fresh install): create it from
//     manifests/multus-crd-helmchart.yaml at that release, and wait for the
//     release. multus follows at the same release.
//   - No HelmChart, but a multus HelmChart (an older box): follow the guards
//     of the stabilizer adoption. Create it only when multus has
//     failurePolicy abort and a plain version (no "+v" build suffix, because
//     that packaging renders the CRD itself, and two releases then own it).
//     Create it at the release that multus runs, so the adoption changes no
//     CRD. Otherwise keep the existing CRD, with a warning: stabilizer claims
//     multus first.
//
// The manifest sets forceConflicts, so a k3s with an older HelmChart CRD
// cannot take it. If the CRD already exists, the step keeps that CRD and
// shows a warning. If it does not exist, the step fails.
func applyMultusCRD(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(path string, data []byte) error, kubectlBin, multusVersion string) error {
	c := components.MustGet(components.MultusCRD)
	desired := c.Target
	if v, ok := c.Canonical(multusVersion); ok {
		desired = v
	}
	state, err := components.LoadHelmChart(componentKubectl, c)
	if err != nil {
		return err
	}
	create := func(version string) error {
		if !helmChartCRDHasForceConflicts() {
			if _, err := componentKubectl("get", "crd", multusCRDName); err != nil {
				return fmt.Errorf("the HelmChart CRD of this k3s has no spec.forceConflicts, so the multus-crd HelmChart cannot be created, and the CRD %s does not exist. Upgrade k3s, then apply again", multusCRDName)
			}
			ch <- wrap("WARNING: the HelmChart CRD of this k3s has no spec.forceConflicts, so the multus-crd HelmChart was not created. The existing multus CRD stays. Upgrade k3s, then apply again.")
			return nil
		}
		ch <- wrap("Applying multus-crd " + version + "...")
		if err := manifests.RenderAndCreate(ch, wrap, write, kubectlBin, "multus-crd-helmchart.yaml", "multus-crd", []manifests.Placeholder{
			{Token: "__MULTUS_CRD_VERSION__", Value: version},
		}); err != nil {
			return err
		}
		return waitForRelease(ch, wrap, c, version)
	}
	if !state.Exists {
		multusState, err := components.LoadHelmChart(componentKubectl, components.MustGet(components.Multus))
		if err != nil {
			return err
		}
		if multusState.Exists {
			var skip string
			desired, skip = multusCRDAdoptionVersion(c, multusState)
			if skip != "" {
				ch <- wrap("WARNING: the multus-crd HelmChart was not created: " + skip + ". The existing multus CRD stays.")
				create = nil
			}
		}
	}
	if create != nil || state.Exists {
		if _, err := ensureComponentVersion(ch, wrap, c, desired, create); err != nil {
			return err
		}
	}
	// kubectl wait on a CRD that does not exist fails at once and does not
	// poll, so poll until the CRD exists first.
	if err := PollUntil(ch, wrap, "Waiting for CRD "+multusCRDName, 60, releaseWait.interval, func() bool {
		_, err := componentKubectl("get", "crd", multusCRDName)
		return err == nil
	}); err != nil {
		return err
	}
	return exec.RunStreamed(ch, wrap, kubectlBin, "wait", "--for=condition=Established", "crd/"+multusCRDName, "--timeout=60s")
}

// multusCRDAdoptionVersion returns the multus-crd version to create on a
// box whose multus HelmChart exists, like the multus-crd adoption of
// stabilizer. skip is not empty when it must not be created yet, and says
// why.
func multusCRDAdoptionVersion(c components.Component, multusState components.HelmChartState) (version, skip string) {
	v, ok := components.ParseVersion(multusState.Version)
	switch {
	case !ok:
		return "", fmt.Sprintf("multus has version %q, which is not a chart version that ruddervirt-setup understands", multusState.Version)
	case v.Build != "":
		return "", fmt.Sprintf("multus runs the %s packaging, which renders the CRD itself. Stabilizer claims multus first", multusState.Version)
	case multusState.FailurePolicy != "abort":
		return "", "the multus HelmChart has no failurePolicy abort. Stabilizer claims multus first"
	}
	version, ok = c.Canonical(multusState.Version)
	if !ok {
		return "", fmt.Sprintf("multus-crd has no chart for multus %s. It follows once multus is at %s or newer", multusState.Version, c.Versions[0].Version)
	}
	return version, ""
}

// ruddervirtStorageChart is the embedded chart in
// internal/manifests/charts that holds the StorageClass, VolumeSnapshotClass,
// and StorageProfile objects that no engine chart has.
const ruddervirtStorageChart = "ruddervirt-storage"

// applyRuddervirtStorage applies manifests/ruddervirt-storage-helmchart.yaml
// with the embedded ruddervirtStorageChart as spec.chartContent, and waits
// for its helm-install Job. With profiles false, it installs the release
// "ruddervirt-storage" (the StorageClass and the VolumeSnapshotClass). With
// profiles true, it installs the release "ruddervirt-storage-profiles" (the
// CDI StorageProfile). They are two releases, because the StorageProfile CRD
// exists only after CDI. See values.yaml of the chart.
func applyRuddervirtStorage(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(path string, data []byte) error, kubectlBin, engine string, profiles bool) error {
	if _, ok := storage.EngineProbes[engine]; !ok {
		return fmt.Errorf("unknown storage engine %q", engine)
	}
	content, err := manifests.PackageChart(ruddervirtStorageChart)
	if err != nil {
		return err
	}
	release := ruddervirtStorageChart
	if profiles {
		release += "-profiles"
	}
	// The install needs spec.forceConflicts, because cdi-controller owns the
	// label app.kubernetes.io/managed-by on the StorageProfile. An older
	// HelmChart CRD drops the field in silence, and the install then
	// conflicts.
	if !helmChartCRDHasForceConflicts() {
		ch <- wrap("WARNING: the HelmChart CRD of this k3s has no spec.forceConflicts. The " + release + " install can fail on a field-manager conflict. Upgrade k3s, then apply again.")
	}
	// A failed release under failurePolicy abort never completes, and a
	// changed HelmChart does not help: helm-controller finds the same failed
	// release and waits again. Up to v2.3.0, the profiles release failed on
	// every openebs cluster (no forceConflicts). Thus remove the failed
	// release records of Helm. This removes only the bookkeeping of Helm,
	// never a cluster object: each object of the chart has
	// helm.sh/resource-policy keep, and takeOwnership adopts it again. A
	// deployed revision before the failed one stays, and Helm upgrades from
	// it.
	cleared, err := clearFailedRelease(release)
	if err != nil {
		return err
	}
	if cleared {
		// The stuck install Job retries on its next pod restart and
		// finds no failed release, so do not stop on it.
		ch <- wrap(fmt.Sprintf("Removed the failed release records of %s, so that Helm installs it again.", release))
	} else {
		// Say now, not after the full job wait, that the release waits
		// for operator intervention.
		stuck, err := components.InstallJobStuck(componentKubectl, "helm-install-"+release)
		if err != nil {
			return err
		}
		if stuck {
			return fmt.Errorf("%s", components.FailedReleaseMessage(release, components.HelmChartNamespace()))
		}
	}
	ch <- wrap(fmt.Sprintf("Applying %s...", release))
	// When the chart or its values changed (after a self-update, for
	// example), the old Complete Job can still exist right after the apply.
	// applyAndWaitForJob waits for the new Job, not for the Job name.
	return applyAndWaitForJob(ch, wrap, "helmchart.helm.cattle.io", release, "helm-install-"+release, func() error {
		return manifests.RenderAndApply(ch, wrap, write, kubectlBin, "ruddervirt-storage-helmchart.yaml", release, []manifests.Placeholder{
			{Token: "__RELEASE_NAME__", Value: release},
			{Token: "__CHART_CONTENT__", Value: content},
			{Token: "__ENGINE__", Value: engine},
			{Token: "__CLASSES__", Value: strconv.FormatBool(!profiles)},
			{Token: "__PROFILES__", Value: strconv.FormatBool(profiles)},
		})
	}, func() error {
		return WaitForHelmInstallJob(ch, wrap, kubectlBin, "kube-system", "job/helm-install-"+release, release)
	})
}

// clearFailedRelease deletes the Helm release Secrets of release that have
// status failed, in the target namespace kube-system. It reports whether it
// deleted one.
func clearFailedRelease(release string) (bool, error) {
	out, err := componentKubectl("-n", "kube-system", "delete", "secret",
		"-l", "owner=helm,name="+release+",status=failed", "--ignore-not-found")
	if err != nil {
		return false, fmt.Errorf("delete the failed release records of %s: %w: %s", release, err, strings.TrimSpace(string(out)))
	}
	return strings.Contains(string(out), " deleted"), nil
}

// applyStorageEngine applies the HelmChart files of engine
// (manifests.StorageEngineManifests) and blocks
// until the engine is ready to provision volumes. Rook-Ceph has its own wait
// (the Ready condition of CephCluster), because the Ceph mons and OSDs start
// in phases that a general "all pods ready" check does not see. Longhorn and
// OpenEBS use a simpler pattern. They wait until their CSI driver registers,
// then until each pod in their namespace is Ready.
func applyStorageEngine(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, write func(string, []byte) error, kubectlBin, engine string) error {
	// Write the manifests on disk again from the embedded copy before
	// kubectl reads them. The doc comment of manifests.WriteStorageManifests
	// explains why this, and not Ignition, keeps the engine of an installed
	// host upgradable.
	paths, err := manifests.WriteStorageManifests(ch, wrap, write, engine)
	if err != nil {
		return err
	}
	// Rook-Ceph has its own wait. Longhorn and OpenEBS use the general wait,
	// with the values from internal/storage.EngineProbes. Thus the CSIDriver
	// and namespace that this waits on are always the same as the values
	// that storage.DetectClusterEngine reads.
	probe, ok := storage.EngineProbes[engine]
	if !ok {
		return fmt.Errorf("unknown storage engine %q", engine)
	}
	if engine == "rook-ceph" {
		return applyRookCeph(ch, wrap, kubectlBin, paths)
	}
	return applyGenericStorageEngine(ch, wrap, kubectlBin, engine, paths, probe.Namespace, probe.CSIDriver)
}

func applyRookCeph(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, kubectlBin string, paths []string) error {
	ch <- wrap("Applying rook-ceph...")
	if err := applyFiles(ch, wrap, kubectlBin, paths); err != nil {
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

// applyFiles runs kubectl apply -f on each path in order.
func applyFiles(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, kubectlBin string, paths []string) error {
	for _, p := range paths {
		if err := exec.RunStreamed(ch, wrap, kubectlBin, "apply", "-f", p); err != nil {
			return err
		}
	}
	return nil
}

// applyGenericStorageEngine applies the HelmChart files in paths. Then it
// waits until csiDriver registers and until each pod in namespace is Ready.
// Longhorn and OpenEBS use this readiness pattern. manifestDir is the engine
// name, for the progress messages.
func applyGenericStorageEngine(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, kubectlBin, manifestDir string, paths []string, namespace, csiDriver string) error {
	ch <- wrap(fmt.Sprintf("Applying %s...", manifestDir))
	if err := applyFiles(ch, wrap, kubectlBin, paths); err != nil {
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
