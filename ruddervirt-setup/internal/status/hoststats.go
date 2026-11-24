// SPDX-License-Identifier: GPL-3.0-only

package status

import (
	"bufio"
	"context"
	"os"
	"strconv"
	"strings"

	"ruddervirt-setup/internal/exec"
)

// HostStats is the "System" summary of the home screen: the CPU and memory
// load, the disk space, and the running KubeVirt VMs. Each *Known flag is
// false until its reading succeeded one time. Thus the renderer
// (internal/tui/render.go) leaves out a number that it does not know, and
// does not show a wrong zero.
type HostStats struct {
	CPUPercent float64
	CPUKnown   bool

	MemUsedGiB  float64
	MemTotalGiB float64
	MemPercent  float64
	MemKnown    bool

	DiskFreeGiB  float64
	DiskTotalGiB float64
	DiskKnown    bool

	VMRunning int
	VMTotal   int
	VMKnown   bool
}

// CPUSample is one reading of the total "cpu" line of /proc/stat, in
// jiffies. /proc/stat has only cumulative counters. Thus two samples, one
// interval apart, give "CPU busy since the last check" (see
// cpuPercentBetween). The type is exported, but its fields are not. The
// model in package main keeps the last sample between fetches
// (hostStatsMsg).
type CPUSample struct {
	idle  uint64
	total uint64
}

// FetchHostStats is the synchronous body of fetchHostStatsCmd in package
// main. It is a separate function, so code can call it without a running
// tea.Program, for example in tests. It also returns the CPU sample that it
// read, because the caller needs that sample as the base for the next round.
//
// engine is cfg.Storage.Engine. configSaved comes from the caller
// (config.ConfigSaved), because this package cannot import package main. See
// the fetchHostStats adapter in package main.
func FetchHostStats(engine string, prevSample CPUSample, configSaved func() bool) (HostStats, CPUSample) {
	var stats HostStats
	sample := prevSample

	if cur, ok := readCPUSample(); ok {
		sample = cur
		if pct, ok := cpuPercentBetween(prevSample, cur); ok {
			stats.CPUPercent = pct
			stats.CPUKnown = true
		}
	}

	if used, total, pct, ok := readMemStats(); ok {
		stats.MemUsedGiB = used
		stats.MemTotalGiB = total
		stats.MemPercent = pct
		stats.MemKnown = true
	}

	// The disk capacity and the VM counts need a live cluster. For openebs,
	// they need root privilege to read the LVM state of the host. The
	// conditions are the same as in FetchServiceStatuses (a system that is
	// new or has no configuration, or no cached sudo ticket).
	const kubectlBin = "/usr/local/bin/kubectl"
	if configSaved() && HaveNonInteractiveSudo() {
		if free, total, ok := storageEngineCapacity(kubectlBin, engine); ok {
			stats.DiskFreeGiB = free
			stats.DiskTotalGiB = total
			stats.DiskKnown = true
		}
		if running, total, ok := fetchVMCounts(kubectlBin); ok {
			stats.VMRunning = running
			stats.VMTotal = total
			stats.VMKnown = true
		}
	}

	return stats, sample
}

// cpuIdleField is the index of the idle-time field in the "cpu" line of
// /proc/stat, after the leading "cpu" token. See `man proc` (5).
const cpuIdleField = 3

func readCPUSample() (CPUSample, bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return CPUSample{}, false
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	if !scanner.Scan() {
		return CPUSample{}, false
	}
	fields := strings.Fields(scanner.Text())
	if len(fields) < cpuIdleField+2 || fields[0] != "cpu" {
		return CPUSample{}, false
	}

	var total uint64
	for _, f := range fields[1:] {
		v, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			return CPUSample{}, false
		}
		total += v
	}
	idle, err := strconv.ParseUint(fields[1+cpuIdleField], 10, 64)
	if err != nil {
		return CPUSample{}, false
	}
	return CPUSample{idle: idle, total: total}, true
}

// cpuPercentBetween reports the CPU busy percentage between two samples, one
// refresh interval apart. It returns no value if there is no earlier sample
// yet (the first fetch after startup), or if the counters did not change
// (two reads too close together, or a reset).
func cpuPercentBetween(prev, cur CPUSample) (float64, bool) {
	if prev.total == 0 || cur.total <= prev.total {
		return 0, false
	}
	totalDelta := cur.total - prev.total
	idleDelta := cur.idle - prev.idle
	return (1 - float64(idleDelta)/float64(totalDelta)) * 100, true
}

// bytesPerGiB changes the kB numbers of /proc/meminfo and the byte numbers
// of the storage engines into GiB, the unit that the renderer
// (internal/tui/render.go) shows.
const bytesPerGiB = 1024 * 1024 * 1024

func readMemStats() (usedGiB, totalGiB, percent float64, ok bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, 0, false
	}
	defer f.Close()

	var totalKB, availKB uint64
	var haveTotal, haveAvail bool
	scanner := bufio.NewScanner(f)
	for scanner.Scan() && !(haveTotal && haveAvail) {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalKB, err = strconv.ParseUint(fields[1], 10, 64)
			haveTotal = err == nil
		case "MemAvailable:":
			availKB, err = strconv.ParseUint(fields[1], 10, 64)
			haveAvail = err == nil
		}
	}
	if !haveTotal || !haveAvail || totalKB == 0 {
		return 0, 0, 0, false
	}

	const bytesPerKB = 1024
	totalGiB = float64(totalKB) * bytesPerKB / bytesPerGiB
	usedGiB = float64(totalKB-availKB) * bytesPerKB / bytesPerGiB
	percent = float64(totalKB-availKB) / float64(totalKB) * 100
	return usedGiB, totalGiB, percent, true
}

// fetchVMCounts asks KubeVirt how many VirtualMachineInstances exist and how
// many are Running. A failure is not an error, like the kubectl checks in
// FetchServiceStatuses, because a node that is new or is still installing
// has no vmi CRD yet.
func fetchVMCounts(kubectlBin string) (running, total int, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), StatusCheckTimeout)
	defer cancel()
	out, err := exec.RunNonInteractive(ctx, kubectlBin, "get", "vmi", "-A", "--no-headers", "-o", "custom-columns=PHASE:.status.phase").Output()
	if err != nil {
		return 0, 0, false
	}
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		return 0, 0, true
	}
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		total++
		if line == "Running" {
			running++
		}
	}
	return running, total, true
}
