#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-only
#
# The login shell of the admin user. An interactive login (console or SSH)
# starts the Rudder Virt OS setup menu. All other use (scp, sftp, `ssh host
# <cmd>`, `su -c`, or the shell option of the menu) works like a usual bash
# login shell.
set -uo pipefail

# Non-interactive commands: `ruddervirt-shell -c "<cmd>"` (scp, the shell
# path of sftp, `ssh host <cmd>`, `su admin -c ...`). Run them under bash.
if [ "${1:-}" = "-c" ]; then
  exec /bin/bash "$@"
fi

# Start the setup menu only for a real interactive login that did not already
# go to a shell, and only when the menu exists.
if [ -z "${RUDDERVIRT_SHELL:-}" ] && [ -t 0 ] && [ -x /usr/local/bin/ruddervirt-setup ]; then
  exec /usr/local/bin/ruddervirt-setup
fi

# If not, use a usual login shell.
exec /bin/bash -l "$@"
