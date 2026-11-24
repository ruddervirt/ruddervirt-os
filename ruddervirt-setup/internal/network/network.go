// SPDX-License-Identifier: GPL-3.0-only

package network

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"ruddervirt-setup/internal/exec"
)

// NetworkConfig holds the network configuration of the operator. It is saved
// as Config.Network.
type NetworkConfig struct {
	// InterfaceName is the internet-facing interface, which has the default
	// route. If it is empty, the install finds it (see
	// DetectDefaultInterface and ResolveNetworkForInstall below).
	InterfaceName string `yaml:"interface_name"`
	// Addressing is "dhcp" or "static". The fields below apply, and are
	// required, only for "static". ApplyNetworkConfig uses nmcli to apply
	// them to InterfaceName.
	Addressing string   `yaml:"addressing"`
	StaticIP   string   `yaml:"static_ip"`
	Prefix     int      `yaml:"prefix"`
	Gateway    string   `yaml:"gateway"`
	DNSServers []string `yaml:"dns_servers"`
	PodCIDR    string   `yaml:"pod_cidr"`
	SvcCIDR    string   `yaml:"svc_cidr"`
}

// DetectDefaultInterface returns the interface that has the default route of
// the machine. It reads the kernel routing table directly.
func DetectDefaultInterface() (string, error) {
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return "", err
	}

	bestIface := ""
	bestMetric := -1
	lines := strings.Split(string(data), "\n")
	for _, line := range lines[1:] { // first line is the header
		fields := strings.Fields(line)
		if len(fields) < 7 {
			continue
		}
		iface, dest, metricField := fields[0], fields[1], fields[6]
		if dest != "00000000" { // only the default route (0.0.0.0/0)
			continue
		}
		metric, err := strconv.Atoi(metricField)
		if err != nil {
			continue
		}
		if bestMetric == -1 || metric < bestMetric {
			bestMetric = metric
			bestIface = iface
		}
	}

	if bestIface == "" {
		return "", fmt.Errorf("no default route found")
	}
	return bestIface, nil
}

// ListNetworkInterfaces returns the real network cards that the operator can
// select in Settings. It removes loopback and software interfaces (docker0,
// veth*, br-*, and others). It keeps an interface only if
// /sys/class/net/<iface>/device exists. Only real devices, passed-through
// devices, and virtio devices have this entry.
func ListNetworkInterfaces() ([]string, error) {
	entries, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if name == "lo" {
			continue
		}
		if _, err := os.Stat(filepath.Join("/sys/class/net", name, "device")); err != nil {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// errStaticIncomplete is the error for static addressing without an IP
// address, a prefix, or a gateway.
var errStaticIncomplete = errors.New("static addressing needs an IP address, a prefix, and a gateway. Set them in Settings")

// ResolveLocalIP returns the address that other cluster members use to
// connect to this node. For static addressing, this is the configured static
// IP. If not, it is the IPv4 address that is on the interface now, for
// example a DHCP lease. The value is always found again and is never saved.
func ResolveLocalIP(n NetworkConfig) (string, error) {
	if n.Addressing == "static" {
		if strings.TrimSpace(n.StaticIP) == "" {
			return "", fmt.Errorf("static addressing is selected, but no static IP address is set. Set it in Settings")
		}
		return n.StaticIP, nil
	}

	if strings.TrimSpace(n.InterfaceName) == "" {
		return "", fmt.Errorf("no interface selected")
	}
	iface, err := net.InterfaceByName(n.InterfaceName)
	if err != nil {
		return "", err
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return "", err
	}
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if ip4 := ipNet.IP.To4(); ip4 != nil {
			return ip4.String(), nil
		}
	}
	return "", fmt.Errorf("no IPv4 address currently assigned to %s", n.InterfaceName)
}

// ResolveNetworkForInstall is the network check before an install. If the
// interface is not set, it finds the interface. For "static", it makes sure
// that the IP, the prefix, and the gateway are set. If the install must
// stop, it returns an error that names the missing value.
func ResolveNetworkForInstall(n *NetworkConfig) error {
	if strings.TrimSpace(n.InterfaceName) == "" {
		iface, err := DetectDefaultInterface()
		if err != nil {
			return fmt.Errorf("no network interface found because there is no default route. Before you install, set the interface in Settings")
		}
		n.InterfaceName = iface
	}

	if n.Addressing == "static" {
		if strings.TrimSpace(n.StaticIP) == "" || n.Prefix <= 0 || strings.TrimSpace(n.Gateway) == "" {
			return errStaticIncomplete
		}
	}

	return nil
}

// nmcliBin is the NetworkManager CLI, which Fedora CoreOS includes.
const nmcliBin = "/usr/bin/nmcli"

// connectionNameFor returns the NetworkManager connection profile that is
// bound to iface now. If there is no profile, it creates a new ethernet
// profile.
func connectionNameFor(iface string) (string, error) {
	out, err := exec.RunPrivileged(nmcliBin, "-t", "-f", "GENERAL.CONNECTION", "device", "show", iface).Output()
	if err == nil {
		name := strings.TrimPrefix(strings.TrimSpace(string(out)), "GENERAL.CONNECTION:")
		if name != "" && name != "--" {
			return name, nil
		}
	}

	if out, err := exec.RunPrivileged(nmcliBin, "con", "add", "type", "ethernet", "con-name", iface, "ifname", iface).CombinedOutput(); err != nil {
		return "", exec.WrapCmdErr(out, err)
	}
	return iface, nil
}

// ApplyNetworkConfig uses nmcli to configure n.InterfaceName to match n:
// DHCP, or a static IP, prefix, gateway, and DNS. The install pipeline calls
// it. Settings only validates and saves the network values. Settings never
// changes the live interface.
func ApplyNetworkConfig(n NetworkConfig) error {
	iface := strings.TrimSpace(n.InterfaceName)
	if iface == "" {
		return fmt.Errorf("no interface selected")
	}

	conName, err := connectionNameFor(iface)
	if err != nil {
		return fmt.Errorf("finding connection for %s: %w", iface, err)
	}

	var args []string
	switch n.Addressing {
	case "static":
		if strings.TrimSpace(n.StaticIP) == "" || n.Prefix <= 0 || strings.TrimSpace(n.Gateway) == "" {
			return errStaticIncomplete
		}
		args = []string{
			"con", "mod", conName,
			"ipv4.method", "manual",
			"ipv4.addresses", fmt.Sprintf("%s/%d", n.StaticIP, n.Prefix),
			"ipv4.gateway", n.Gateway,
			"ipv4.dns", strings.Join(n.DNSServers, ","),
		}
	default: // "dhcp"
		args = []string{
			"con", "mod", conName,
			"ipv4.method", "auto",
			"ipv4.addresses", "",
			"ipv4.gateway", "",
			"ipv4.dns", "",
		}
	}

	if out, err := exec.RunPrivileged(nmcliBin, args...).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	if out, err := exec.RunPrivileged(nmcliBin, "con", "up", conName).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	return nil
}
