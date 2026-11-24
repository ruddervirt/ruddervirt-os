#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-only
#
# Apply the Rudder Virt OS branding on the installed system. It runs on each
# boot, so it stays correct after OS updates. It changes:
#   - PRETTY_NAME in /etc/os-release. The rest of the file stays the same as
#     the read-only /usr/lib/os-release. Only PRETTY_NAME changes.
#   - The GRUB/BLS boot-menu entry titles under /boot/loader/entries. ostree
#     writes these again on each deployment, so the script applies the
#     branding again.
#
# The branding is cosmetic. A failure is not an error, and the script never
# fails the unit.
set -uo pipefail

PRETTY_NAME="Rudder Virt OS"

brand_os_release() {
  local src="/usr/lib/os-release" dest="/etc/os-release" tmp
  [[ -r "${src}" ]] || return 0
  tmp="${dest}.tmp"
  if /usr/bin/sed -e "s|^PRETTY_NAME=.*|PRETTY_NAME=\"${PRETTY_NAME}\"|" "${src}" > "${tmp}"; then
    /usr/bin/chmod 0644 "${tmp}"
    /usr/bin/mv -f "${tmp}" "${dest}"
    /usr/sbin/restorecon "${dest}" 2>/dev/null || true
  else
    /usr/bin/rm -f "${tmp}"
  fi
}

brand_boot_entries() {
  # If there is nothing to change (already branded, or no entries), skip the
  # remount, so /boot stays read-only in the usual case.
  /usr/bin/grep -sq 'Fedora CoreOS' /boot/loader/entries/*.conf || return 0

  # /boot is mounted read-only on Fedora CoreOS. Mount it read-write only
  # long enough to write the titles, then mount it read-only again.
  /usr/bin/mount -o remount,rw /boot 2>/dev/null || return 0
  local entry
  for entry in /boot/loader/entries/*.conf; do
    [[ -f "${entry}" ]] || continue
    /usr/bin/sed -i 's/Fedora CoreOS/Rudder Virt OS/g' "${entry}" 2>/dev/null || true
  done
  /usr/bin/mount -o remount,ro /boot 2>/dev/null || true
}

brand_os_release || true
brand_boot_entries || true
exit 0
