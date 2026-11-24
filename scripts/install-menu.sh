#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-only
#
# This is the pre-install script for `coreos-installer iso customize
# --pre-install`. It runs as part of the auto-install service at boot, before
# the install. It shows an interactive menu on the console, so the operator
# can select the target disk. Then it writes an installer configuration
# fragment that coreos-installer reads to set --dest-device.
set -euo pipefail

INSTALLER_D="/etc/coreos/installer.d"
DEST_FILE="${INSTALLER_D}/99-dest-device.yaml"

# The minimum size of the target disk. The Ignition configuration in
# server.bu makes the root partition 102400 MiB (100 GiB). The script
# requires two times that (200 GiB), so the operator has space for /var and
# other use on top of the OS.
MIN_DISK_MIB=204800
MIN_DISK_BYTES=$((MIN_DISK_MIB * 1024 * 1024))

# Connect stdio to the operator console. The auto-install service has no
# interactive stdin. /dev/console is the operator console that the kernel and
# systemd select (VGA tty or serial). This is more reliable than a fixed
# /dev/tty1, which is wrong on headless and serial systems.
if [[ -c /dev/console ]]; then
  exec </dev/console >/dev/console 2>&1
fi

# coreos-installer runs this as an early-boot service. Thus the "[ OK ]
# Started ..." status lines of systemd and kernel log messages mix with the
# prompt on the console. Stop both while the script runs, and restore them on
# exit, so the operator still sees the install and boot progress after.
restore_console() {
  kill -s RTMIN+20 1 2>/dev/null || true   # systemd: re-enable show-status
}
trap restore_console EXIT
kill -s RTMIN+21 1 2>/dev/null || true     # systemd: disable show-status
if [[ -w /proc/sys/kernel/printk ]]; then
  /usr/bin/printf '%s\n' "1 4 1 7" > /proc/sys/kernel/printk 2>/dev/null || true
fi
# Let PID 1 handle the signal and print any pending status lines. Then clear
# the screen, so earlier boot output does not fill the menu.
/usr/bin/sleep 1
/usr/bin/printf '\033[2J\033[3J\033[H'

say() { /usr/bin/printf '%s\n' "$*"; }
banner() {
  say ""
  say "================================================================"
  say "  $*"
  say "================================================================"
}
fail() { say "ERROR: $*" >&2; exit 1; }

# For a destructive selection, the operator must type "yes" to confirm.
confirm_wipe() {
  local dev="$1"
  banner "CONFIRM: The installer ERASES ${dev} and installs the OS on it"
  while :; do
    /usr/bin/printf "Type 'yes' to ERASE %s and continue, or 'no' to abort: " "${dev}"
    local reply
    read -r reply || fail "No input on the console. Stopping the install."
    case "${reply}" in
      yes|YES|y|Y) return 0 ;;
      no|NO|n|N)   fail "Stopped by the operator." ;;
      *)           say "Type 'yes' or 'no'." ;;
    esac
  done
}

# Change a source device (a partition or a whole disk) to its parent whole
# disk. Record it as part of the live boot medium, which the candidate list
# leaves out.
live_disks=""
add_live_disk() {
  local dev="$1" pk
  [[ -n "${dev}" ]] || return 0
  pk="$(/usr/bin/lsblk -no PKNAME "${dev}" 2>/dev/null | /usr/bin/head -n1 || true)"
  if [[ -n "${pk}" ]]; then
    live_disks="${live_disks} /dev/${pk}"
  else
    live_disks="${live_disks} ${dev}"
  fi
}

# Find the devices of the live environment, so the script never offers them.
for mp in / /run/media/iso /sysroot /boot; do
  src="$(/usr/bin/findmnt -nro SOURCE --target "${mp}" 2>/dev/null | /usr/bin/head -n1 || true)"
  add_live_disk "${src}"
done
while read -r src; do
  add_live_disk "${src}"
done < <(/usr/bin/findmnt -nro SOURCE -t iso9660,squashfs,overlay 2>/dev/null || true)

is_live_disk() {
  local cand="$1" d
  for d in ${live_disks}; do
    [[ "${cand}" == "${d}" ]] && return 0
  done
  return 1
}

# List the candidate whole disks: TYPE==disk, without pseudo devices and the
# live boot medium.
candidates=()
labels=()
while read -r name type; do
  [[ "${type}" == "disk" ]] || continue
  case "${name}" in
    /dev/loop*|/dev/ram*|/dev/sr*|/dev/zram*) continue ;;
  esac
  if is_live_disk "${name}"; then
    say "Skipping live boot medium: ${name}"
    continue
  fi
  size="$(/usr/bin/lsblk -dnro SIZE "${name}" 2>/dev/null | /usr/bin/head -n1)"
  size_bytes="$(/usr/bin/lsblk -dnbo SIZE "${name}" 2>/dev/null | /usr/bin/head -n1)"
  if [[ -z "${size_bytes}" ]] || (( size_bytes < MIN_DISK_BYTES )); then
    say "Skipping ${name} (${size:-unknown size}): smaller than the required ${MIN_DISK_MIB} MiB"
    continue
  fi
  model="$(/usr/bin/lsblk -dnro MODEL "${name}" 2>/dev/null | /usr/bin/head -n1)"
  [[ -n "${model}" ]] || model="(unknown model)"
  serial="$(/usr/bin/lsblk -dnro SERIAL "${name}" 2>/dev/null | /usr/bin/head -n1)"
  [[ -n "${serial}" ]] || serial="(no serial)"
  candidates+=("${name}")
  labels+=("${name}  ${size}  ${model}  serial: ${serial}")
done < <(/usr/bin/lsblk -dpno NAME,TYPE)

banner "Rudder Virt OS installer: select the installation disk"
say "WARNING: The installer erases ALL data on the disk that you select."
say ""

chosen=""
if [[ "${#candidates[@]}" -eq 0 ]]; then
  fail "No disk can hold the install. The list leaves out the live boot medium and each disk smaller than ${MIN_DISK_MIB} MiB. Stopping the install."
elif [[ "${#candidates[@]}" -eq 1 ]]; then
  chosen="${candidates[0]}"
  say "One disk can hold the install:"
  say "  ${labels[0]}"
else
  say "Available disks:"
  i=1
  for l in "${labels[@]}"; do
    /usr/bin/printf '  %d) %s\n' "${i}" "${l}"
    i=$((i + 1))
  done
  say ""
  while :; do
    /usr/bin/printf 'Enter the number of the disk to install onto [1-%d]: ' "${#candidates[@]}"
    read -r reply || fail "No input on the console. Stopping the install."
    if [[ "${reply}" =~ ^[0-9]+$ ]] && (( reply >= 1 && reply <= ${#candidates[@]} )); then
      chosen="${candidates[$((reply - 1))]}"
      break
    fi
    say "Invalid selection: '${reply}'. Try again."
  done
fi

[[ -n "${chosen}" ]] || fail "No disk selected."
[[ -b "${chosen}" ]] || fail "The selected path is not a block device: ${chosen}"

confirm_wipe "${chosen}"

umask 022
/usr/bin/mkdir -p "${INSTALLER_D}"
/usr/bin/printf 'dest-device: "%s"\n' "${chosen}" > "${DEST_FILE}"

say ""
say "Selected installation disk: ${chosen}"
say "Wrote ${DEST_FILE}:"
/usr/bin/cat "${DEST_FILE}"
say "Starting the install on ${chosen} ..."
