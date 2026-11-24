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

	if err := DownloadToPrivilegedPath(url, destPath, 0755); err != nil {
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

// DownloadToPrivilegedPath downloads url to a local temporary file, sets its
// mode to mode, and moves it to destPath with exec.RunPrivileged. It is for
// paths in a directory that root owns and that the user of the TUI cannot
// write to.
//
// It is safe only because the install steps run one after the other (see the
// stepDoneMsg handling in launchStep and Update), and the base names of
// destPath are never the same in parallel calls. If either of these changes,
// use os.CreateTemp. It is exported, because kubevirt_bridge.go in package
// main gives it to internal/kubevirt.
func DownloadToPrivilegedPath(url, destPath string, mode os.FileMode) error {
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
// and applies the HelmChart object that results. __KUBE_OVN_VERSION__ comes
// from the Update screen, which uses the supported-versions.yaml allowlist
// that maintainers edit by hand, like KubeVirt and CDI. It is not
// downloaded.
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
// applies kube-ovn and makes sure that it is healthy, as its own phase and
// not as part of PrepareK3sStep. Thus a broken CNI install fails here with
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

	// This labels each control-plane node, also this node. ovn-central and
	// kube-ovn-cni of kube-ovn select on the label. k3s applies the
	// node-label of a configuration file only at the first registration of a
	// node. Thus a node that joined without that line never gets the label
	// in another way.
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

	// Read this before any apply of a KubeVirt CR below. The Aileron restart
	// trigger further down uses it to tell two cases apart. In the first
	// case, Aileron was already running and can now be out of sync with the
	// CR. In the second case, this run installs Aileron for the first time,
	// and Aileron reads the current CR when it starts. A restart in the
	// second case only adds a second rollout of about 30 to 90 seconds.
	aileronExistedBefore := exec.RunPrivileged(kubectlBin, "-n", "ruddervirt-system", "get", "deployment", "aileron").Run() == nil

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

	snapshotClassManifest, err := storageSnapshotClassManifest(engine)
	if err != nil {
		return err
	}

	kubevirtCRChanged, err := applyKubeVirtCDIStep(ch, wrap, write, kubectlBin, kubevirtVersion, cdiVersion)
	if err != nil {
		return err
	}

	// The StorageProfile override of openebs needs the StorageProfile CRD.
	// That CRD is not in the bundle of cdi-operator.yaml, like
	// kubevirts.kubevirt.io and cdis.cdi.kubevirt.io above. It registers
	// only after the CDI operand rolls out, asynchronously, after this loop
	// continues. `kubectl wait` on a CRD that does not exist fails
	// immediately and does not poll. Thus poll until the CRD exists, then
	// wait on it. applyRookCeph does the same for the
	// cephclusters.ceph.rook.io CRD below.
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

	// The rke2-multus chart below does not include the
	// NetworkAttachmentDefinition CRD. The chart tarball has no crds/
	// directory. On real RKE2, the CRD comes as a separate built-in static
	// manifest, but k3s has nothing like it. Thus ruddervirt-setup applies
	// the CRD directly (see manifests/multus-crd.yaml for its source). It
	// must be Established before applyAileronFn runs below, because the
	// Aileron chart applies its own NetworkAttachmentDefinition
	// ("egress-external").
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

// applyKubeVirtCDIStep applies the KubeVirt and CDI operators, CRDs, and
// custom resources to the cluster. It skips each component whose desired
// version is already applied (kubevirt.KubeVirtClusterApplySatisfied and
// CDIClusterApplySatisfied). It marks a component as applied
// (kubevirt.MarkKubeVirtClusterApplied and MarkCDIClusterApplied) after its
// apply succeeds.
//
// It returns whether it applied the KubeVirt component. Only the KubeVirt CR
// has the feature-gate patches of Aileron. Thus a change to CDI only never
// needs the Aileron restart that PrepareK3sStep starts from this value.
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

// restartAileronIfNeeded restarts the Aileron Deployment after this run
// applied the KubeVirt CR again on a cluster where Aileron was already
// running. Aileron adds its required feature gates and emulated machines to
// the KubeVirt CR only one time, when its controller-manager starts. It has
// no watch or reconcile loop that sees a change to the CR.
//
// It skips the restart if this run did not apply the KubeVirt CR again, or
// if Aileron was not running before. On a new install, the first startup of
// Aileron (applyAileronFn, which PrepareK3sStep calls immediately before
// this) already reads the current CR. Another restart only adds a second
// rollout that is not necessary.
func restartAileronIfNeeded(ch chan<- exec.StepMsg, wrap func(string) exec.StepMsg, kubectlBin string, kubevirtCRChanged, aileronExistedBefore bool) error {
	if !kubevirtCRChanged || !aileronExistedBefore {
		return nil
	}
	ch <- wrap("Restarting aileron so it re-applies required KubeVirt feature gates...")
	return exec.RunStreamed(ch, wrap, kubectlBin, "-n", "ruddervirt-system", "rollout", "restart", "deployment/aileron")
}

// applyStorageEngine applies the kustomize overlay for engine and blocks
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
	if err := manifests.WriteStorageManifests(ch, wrap, write, engine); err != nil {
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

// applyGenericStorageEngine applies the kustomize overlay of manifestDir.
// Then it waits until csiDriver registers and until each pod in namespace is
// Ready. Longhorn and OpenEBS use this readiness pattern.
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

// storageSnapshotClassManifest returns the path of the VolumeSnapshotClass
// manifest for the engine, relative to /etc/ruddervirt/manifests.
// PrepareK3sStep applies it at the end, with kubevirt, cdi, and multus.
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
