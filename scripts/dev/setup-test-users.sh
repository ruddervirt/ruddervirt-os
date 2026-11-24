#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-only
#
# Create the passwd users of the ISO again in the Layer-2 test container, so
# it works like a new Rudder Virt OS install (admin login, default password,
# wheel and sudo) and not like a plain root shell. On the real ISO, these
# users come from the Ignition `passwd` section, not from the file overlay.
# Thus `make test-container` must add them itself.
#
# The users come in $USERS_SPEC, one on each line, separated by pipes:
#     name|comma,separated,groups|login-shell|password-hash
# The Makefile makes this list from the generated out/server.ign, so the test
# container always matches what ships. The separator is '|' and not tab, so
# `read` keeps empty fields and does not join runs of IFS whitespace.
set -euo pipefail

# The base image has no mail spool (MAIL_DIR in /etc/login.defs). Create it,
# so useradd does not print a confusing "Creating mailbox file: No such file
# or directory" warning for each user.
mkdir -p /var/spool/mail

while IFS='|' read -r name groups shell hash; do
  [ -n "$name" ] || continue

  # root already exists in the base image. Only its password needs a value.
  if [ "$name" != root ] && ! id "$name" >/dev/null 2>&1; then
    useradd -m "$name"
  fi

  if [ -n "$groups" ]; then
    IFS=, read -ra glist <<< "$groups"
    for g in "${glist[@]}"; do
      getent group "$g" >/dev/null 2>&1 || groupadd "$g"
    done
    usermod -aG "$groups" "$name"
  fi

  [ -n "$shell" ] && usermod -s "$shell" "$name"
  [ -n "$hash" ] && printf '%s:%s\n' "$name" "$hash" | chpasswd -e
done <<< "${USERS_SPEC:-}"

# `while read` returns 1 at EOF. End with a clean status, so callers that
# chain with `&&` (the Makefile recipe) do not treat a successful run as a
# failure.
exit 0
