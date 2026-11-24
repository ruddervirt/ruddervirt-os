# SPDX-License-Identifier: GPL-3.0-only
#
# This Makefile is the one entry point for Rudder Virt OS development.
#
#   make iso              # build the installer ISO -> out/ruddervirt-install-dev-x86_64.iso
#   make iso VERSION=v1   # set a custom version string in the file name
#   make show-ignition    # build, then print the generated Ignition config
#   make boot             # boot the newest ISO in QEMU (needs qemu and a KVM host)
#   make ignition         # render server.bu -> out/server.ign (small, no ISO)
#   make test-rootfs      # write the server.bu files into out/test-rootfs/
#   make test-container   # open a shell in an FCOS userland with the server.bu files in place
#   make clean            # remove the build output

IMAGE     ?= ruddervirt-os-builder
VERSION   ?= dev
# TEST_IMG: the standard Fedora CoreOS image for the Layer-2 test container.
TEST_IMG  ?= quay.io/fedora/fedora-coreos:stable
OUT_DIR   := $(CURDIR)/out
TEST_DISK := $(OUT_DIR)/ruddervirt-test.qcow2
IGNITION  := $(OUT_DIR)/server.ign
ROOTFS    := $(OUT_DIR)/test-rootfs
# TUI_BIN: the Go installer TUI. It is about 10 MB. The Ignition embed limit
# is 256 KiB, so it cannot be a `local:` file in server.ign. Instead, `make
# boot` serves scripts/ over HTTP, and server.bu downloads the binary from
# http://10.0.2.2:$(TUI_SERVE_PORT)/ruddervirt-setup on first boot. 10.0.2.2
# is the QEMU user-net gateway to the host loopback. It is a real file
# target, so make builds it again only when its sources change.
TUI_BIN   := scripts/ruddervirt-setup
# Recursive, not a flat wildcard. The source is in internal/* packages, not
# only in the module root. A plain */*.go wildcard does not track most of the
# tree.
TUI_SRC   := $(shell find ruddervirt-setup -name '*.go' ! -name '*_test.go' 2>/dev/null) \
             ruddervirt-setup/go.mod ruddervirt-setup/go.sum \
             $(shell find ruddervirt-setup -name '*.yaml' 2>/dev/null) \
             $(shell find ruddervirt-setup -name '*.sh' 2>/dev/null)  # go:embed'd scripts
# The port of the HTTP server that serves the dev binary. It must be the same
# as the port in the URL in server.bu.
TUI_SERVE_PORT ?= 8080
# The host port that goes to the aileron-ui NodePort of the guest (30806, the
# default of the aileron Helm chart, see aileronUI.service.nodePort in
# values.yaml of ghcr.io/ruddervirt/charts/aileron). It works only after
# "Applying manifests" installed Aileron.
AILERON_UI_PORT ?= 30806
# BUTANE_IMG: the official Butane image. It renders server.bu to Ignition
# without a full ISO build.
BUTANE_IMG ?= quay.io/coreos/butane:release
RENDER    := scripts/dev/render-ignition-rootfs.py
RUNTIME   := $(shell command -v docker >/dev/null 2>&1 && echo docker || { command -v podman >/dev/null 2>&1 && echo podman; })

SHELL := bash
.SHELLFLAGS := -eu -o pipefail -c
.ONESHELL:
.DEFAULT_GOAL := help

.PHONY: help iso show-ignition boot ignition test-rootfs test-container clean build-tui test-tui lint

help:  ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) \
	  | awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-16s\033[0m %s\n",$$1,$$2}'

iso:  ## Build the installer ISO into out/ (VERSION=, ARGS=)
	@[ -n "$(RUNTIME)" ] || { echo "Error: neither docker nor podman found in PATH." >&2; exit 1; }
	mkdir -p "$(OUT_DIR)"
	echo ">>> Building $(IMAGE) image ($(RUNTIME))"
	$(RUNTIME) build -t "$(IMAGE)" .
	echo ">>> Building installer ISO into $(OUT_DIR)"
	$(RUNTIME) run --rm -t -v "$(OUT_DIR):/output" "$(IMAGE)" --version "$(VERSION)" $(ARGS)
	echo ">>> Done. ISOs in $(OUT_DIR):"
	ls -lh "$(OUT_DIR)"/*.iso 2>/dev/null || echo "  (no ISO produced)"

show-ignition:  ## Build and print the generated Ignition config
	$(MAKE) iso ARGS=--show-ignition

boot: iso $(TUI_BIN)  ## Boot the newest ISO in QEMU (KVM if available; needs qemu, a KVM host)
	command -v qemu-system-x86_64 >/dev/null 2>&1 || { echo "Error: qemu-system-x86_64 not found." >&2; exit 1; }
	iso="$$(ls -t "$(OUT_DIR)"/*.iso 2>/dev/null | head -1 || true)"
	[ -n "$$iso" ] || { echo "Error: no ISO to boot (run 'make iso' first)." >&2; exit 1; }
	# Serve the new TUI binary to the guest. The binary is too large for
	# Ignition, so server.bu downloads it from
	# http://10.0.2.2:$(TUI_SERVE_PORT)/ruddervirt-setup on first boot.
	# 10.0.2.2 is the QEMU user-net gateway to the host loopback, so a server
	# on 127.0.0.1 is sufficient. The EXIT trap keeps it running for the full
	# run, so it is still up when the first-boot Ignition of the installed
	# system runs.
	echo ">>> Serving scripts/ on 127.0.0.1:$(TUI_SERVE_PORT) for guest binary fetch"
	( cd scripts && exec python3 -m http.server "$(TUI_SERVE_PORT)" --bind 127.0.0.1 ) >/dev/null 2>&1 &
	serve_pid=$$!
	trap 'kill $$serve_pid 2>/dev/null || true' EXIT
	# Start each run with a new disk, so each boot does a clean install. The
	# installer requires at least 200 GiB (204800 MiB), plus space for /var
	# and the GPT overhead. qcow2 is sparse, so 240G uses almost no real
	# space.
	rm -f "$(TEST_DISK)"
	echo ">>> Creating fresh test disk $(TEST_DISK) (240G)"
	qemu-img create -f qcow2 "$(TEST_DISK)" 240G
	kvm=""
	if [ -r /dev/kvm ] && [ -w /dev/kvm ]; then
	  kvm="-accel kvm -cpu host"
	else
	  echo ">>> /dev/kvm not usable; running under (slow) emulation"
	fi
	# Use a GUI window if there is a display. If not, run headless over VNC.
	if [ -n "$${DISPLAY:-}" ]; then
	  display="-vga virtio -display gtk"
	else
	  display="-vga virtio -display none -vnc 127.0.0.1:0"
	  echo ">>> Headless: VNC on 127.0.0.1:5900"
	  echo "    Tunnel from your machine:  ssh -L 5900:localhost:5900 <this-host>"
	  echo "    then point a VNC client at localhost:5900"
	fi
	# The boot order is disk first. An empty disk goes on to the ISO
	# (install). After the install, the disk boots the installed system.
	echo ">>> Booting $${iso##*/} in QEMU"
	echo ">>> Aileron UI (once installed) will be reachable at http://localhost:$(AILERON_UI_PORT)"
	qemu-system-x86_64 \
	  -name ruddervirt-test \
	  -machine q35 $$kvm \
	  -smp 8 -m 16384 \
	  -drive file="$(TEST_DISK)",if=virtio,format=qcow2 \
	  -cdrom "$$iso" \
	  -boot order=cd \
	  -nic user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:2222-:22,hostfwd=tcp:127.0.0.1:$(AILERON_UI_PORT)-:30806 \
	  $$display

build-tui: $(TUI_BIN)  ## Build the Go TUI binary (scripts/ruddervirt-setup)

$(TUI_BIN): $(TUI_SRC)
	cd ruddervirt-setup && go build -ldflags "-X ruddervirt-setup/internal/versions.Version=$(VERSION)" -o ../scripts/ruddervirt-setup .

test-tui:  ## Run the Go TUI's unit tests (vet + race-enabled tests)
	cd ruddervirt-setup && go vet ./... && go test -race ./...

# This is separate from test-tui, so the fast vet and test loop stays fast
# for local work. CI runs the linter as its own step with
# golangci-lint-action (which handles the install and the cache), not with
# this target. See .github/workflows/ci.yml.
#
# The configuration is in ruddervirt-setup/.golangci.yml. depguard enforces
# the dependency direction of the internal/ packages (see the header comment
# of that file). Locally, golangci-lint must be on PATH:
# https://golangci-lint.run/docs/welcome/install/local/
lint:  ## Run golangci-lint over the Go TUI (must be installed locally)
	cd ruddervirt-setup && golangci-lint run ./...

ignition:  ## Render server.bu -> out/server.ign (via the Butane container)
	@[ -n "$(RUNTIME)" ] || { echo "Error: neither docker nor podman found in PATH." >&2; exit 1; }
	mkdir -p "$(OUT_DIR)"
	$(RUNTIME) run --rm -i -v "$(CURDIR):/pwd:ro" -w /pwd "$(BUTANE_IMG)" \
	  --files-dir . --strict server.bu > "$(IGNITION)"
	echo ">>> Wrote $(IGNITION)"

test-rootfs: ignition $(TUI_BIN)  ## Materialize the server.bu-injected files into out/test-rootfs/
	rm -rf "$(ROOTFS)"
	# The setup TUI comes from a remote source: URL that works only during
	# the real boot (the QEMU host loopback), so the renderer skips it. Put
	# the binary that was built locally in its place, so the test container
	# has the same admin menu as the ISO.
	LOCAL_FILE_OVERRIDES="/usr/local/bin/ruddervirt-setup=$(TUI_BIN)" \
	  python3 "$(RENDER)" "$(IGNITION)" "$(ROOTFS)"

clean:  ## Remove build artifacts (ISOs, test disk, ignition, rootfs)
	rm -rf "$(OUT_DIR)"/*.iso "$(OUT_DIR)"/*.qcow2 "$(IGNITION)" "$(ROOTFS)"

test-container: test-rootfs  ## Layer 2: open an admin shell in an FCOS userland with the server.bu files in place
	@[ -n "$(RUNTIME)" ] || { echo "Error: neither docker nor podman found in PATH." >&2; exit 1; }
	# Put the rendered server.bu files over the FCOS image and open the admin
	# login shell. Thus you can look at a realistic /etc/ruddervirt, the
	# /usr/local/bin helpers, and other files, as the same admin user without
	# privilege that the ISO boots into (not root). The --overwrite option of
	# tar replaces existing /etc symlinks (resolv.conf, hostname) like
	# Ignition does. --keep-directory-symlink goes into the directory
	# symlinks of FCOS (/usr/local, /opt) and does not fail on them. -it is
	# added only when a terminal is attached, so this also works (overlay,
	# then exit) in non-interactive environments like CI.
	#
	# The admin and root users of the ISO are in the Ignition `passwd`
	# section, not in the file overlay. Thus make them again here from the
	# generated ignition (one source of truth), and give the list to
	# setup-test-users.sh in the container. python3 is already a dependency
	# on the host (http.server, render). The FCOS image has no python3. There
	# is one line for each user: name|groups(comma)|shell|password-hash. The
	# | separator prevents read from joining empty fields.
	users_spec="$$(python3 -c 'import json,sys; users=json.load(open(sys.argv[1])).get("passwd",{}).get("users",[]); print("\n".join("|".join([u.get("name",""), ",".join(u.get("groups",[])), u.get("shell",""), u.get("passwordHash","")]) for u in users if u.get("name")))' "$(IGNITION)")"
	tty=""; [ -t 0 ] && [ -t 1 ] && tty="-it"
	if [ -n "$$tty" ]; then
	  printf '\n\033[1;33m============================================================\033[0m\n'
	  printf '\033[1;33m  ⚠  YOU ARE ENTERING THE TEST CONTAINER (as admin)\033[0m\n'
	  printf '\033[1;33m  Press Ctrl+D (or type "exit") to leave and return here.\033[0m\n'
	  printf '\033[1;33m============================================================\033[0m\n\n'
	fi
	$(RUNTIME) run --rm $$tty \
	  -e USERS_SPEC="$$users_spec" \
	  -v "$(ROOTFS):/rootfs:ro" \
	  -v "$(CURDIR)/scripts/dev/setup-test-users.sh:/setup-test-users.sh:ro" \
	  "$(TEST_IMG)" \
	  /bin/bash -c 'tar -C /rootfs -cf - . | tar -C / --overwrite --keep-directory-symlink -xf - && /setup-test-users.sh && exec runuser -l admin'
