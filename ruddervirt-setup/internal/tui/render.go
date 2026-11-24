// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"fmt"
	"strings"
	"time"

	"ruddervirt-setup/internal/status"
)

// serviceStatusLine formats the Services row of the home screen. It is one
// line, and the color of each bullet shows the state (see StateBullet). It
// returns "" until the first result of fetchServiceStatusesCmd (package
// main) arrives.
func serviceStatusLine(statuses []status.ServiceStatus) string {
	if len(statuses) == 0 {
		return ""
	}
	parts := make([]string, len(statuses))
	for i, st := range statuses {
		parts[i] = fmt.Sprintf("%s %s", StateBullet(st.State), st.Name)
	}
	return strings.Join(parts, "   ")
}

// RenderHomeStatus formats the "Status" block of the home screen. It puts
// Services (serviceStatusLine) and System (hostStatsLine) under one header,
// not two, so the menu below has more lines. It renders nothing until at
// least one row has content.
//
// This is the display half. The fetch half is in internal/status, which this
// package imports. Domain packages must never import internal/tui, so the
// dependency goes only from tui to status.
func RenderHomeStatus(statuses []status.ServiceStatus, hs status.HostStats, updatedAt time.Time, termWidth int) string {
	svcLine := serviceStatusLine(statuses)
	sysLine := hostStatsLine(hs)
	if svcLine == "" && sysLine == "" {
		return ""
	}
	header := "Status"
	if !updatedAt.IsZero() {
		header = fmt.Sprintf("Status (updated %s ago)", formatAge(time.Since(updatedAt)))
	}
	var b strings.Builder
	b.WriteString(HelpStyle.Render(header) + "\n")
	if svcLine != "" {
		// Use WrapIndented, not "  "+svcLine, so that a narrow terminal
		// wraps this line correctly and does not cut it off.
		b.WriteString(WrapIndented(svcLine, 2, termWidth) + "\n")
	}
	if sysLine != "" {
		b.WriteString(WrapIndented(sysLine, 2, termWidth) + "\n")
	}
	b.WriteString("\n")
	return b.String()
}

// formatAge renders d for the "updated ... ago" hint on the home screen,
// rounded to full seconds or minutes.
func formatAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	return d.Round(time.Second).String()
}

// formatGiB renders a GiB number for the Mem row of the home screen. Above
// 1024, it changes to TiB, so the total of a large server is not a number
// with 4 or 5 digits.
func formatGiB(v float64) string {
	if v >= 1024 {
		return fmt.Sprintf("%.1f TiB", v/1024)
	}
	return fmt.Sprintf("%.0f GiB", v)
}

// formatDiskGi renders a GiB number for the Disk row of the home screen.
// Above 1024, it changes to TiB like formatGiB. But it has no space before
// the unit. The "MGi" style of Disk is older than the "M GiB" style of Mem,
// and this keeps the Disk format for the usual case (less than 1 TiB).
func formatDiskGi(v float64) string {
	if v >= 1024 {
		return fmt.Sprintf("%.1fTi", v/1024)
	}
	return fmt.Sprintf("%.0fGi", v)
}

// formatDiskUsage renders the Disk number of the home screen as "MGi
// used/NGi total - X% (YGi free)". The used percentage gets a color from
// StyleUsagePercent. It starts with "used", like Mem, so the number agrees
// with the colored percentage next to it.
func formatDiskUsage(freeGiB, totalGiB float64) string {
	usedGiB := totalGiB - freeGiB
	usedPercent := 0.0
	if totalGiB > 0 {
		usedPercent = usedGiB / totalGiB * 100
	}
	return fmt.Sprintf("%s used/%s total - %s (%s free)", formatDiskGi(usedGiB), formatDiskGi(totalGiB), StyleUsagePercent(usedPercent), formatDiskGi(freeGiB))
}

// hostStatsLine formats the System row of the home screen: the CPU, memory,
// disk, and VM numbers on one line. It returns "" until the first result of
// fetchHostStatsCmd (package main) has content.
func hostStatsLine(hs status.HostStats) string {
	var parts []string
	if hs.CPUKnown {
		parts = append(parts, fmt.Sprintf("CPU %s", StyleUsagePercent(hs.CPUPercent)))
	}
	if hs.MemKnown {
		parts = append(parts, fmt.Sprintf("Mem %s (%s / %s)", StyleUsagePercent(hs.MemPercent), formatGiB(hs.MemUsedGiB), formatGiB(hs.MemTotalGiB)))
	}
	if hs.DiskKnown {
		parts = append(parts, fmt.Sprintf("Disk %s", formatDiskUsage(hs.DiskFreeGiB, hs.DiskTotalGiB)))
	}
	if hs.VMKnown {
		parts = append(parts, fmt.Sprintf("VMs %d running / %d total", hs.VMRunning, hs.VMTotal))
	}
	return strings.Join(parts, "   ")
}
