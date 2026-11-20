# Rudder Virt OS

Rudder Virt OS is an operating system for building, hosting, and running virtual machines (VMs) that you can clone. It includes the software and the configuration that the open-source [aileron](https://github.com/ruddervirt/aileron) project needs.

## Who this is for

If you want a general way to build and use VMs, use [Proxmox VE](https://www.proxmox.com/en/products/proxmox-virtual-environment/overview). Rudder Virt OS is for one use: VMs that you build from a declaration (a file that describes the VM). It makes fixed decisions about the VM lifecycle. For example, it uses build manifests, scripted builds, and isolated virtual private networks. [The mental model](https://ruddervirt.com/docs/building/mental-model) explains these decisions.

Rudder Virt OS is the base for a self-hosted VM Deployment Zone on ruddervirt.com. You cannot use it without coordination with Rudder Virt. To start, send an email to [selfhosted@ruddervirt.com](mailto:selfhosted@ruddervirt.com).

## Getting started

### 1. Make the install media

1. Download the latest installer ISO from the [Releases page](../../releases).
2. Write the ISO to a USB flash drive. You can use [balenaEtcher](https://www.balena.io/etcher) or [Rufus](https://rufus.ie/en/).

### 2. Install

Do not select a drive that holds data that you need. The installer erases all data on the drive that you select.

1. Start the server from the USB drive.
2. Select the target disk in the installer, and confirm it.

### 3. Set up the system

1. Log in on the console or over SSH. The user name is `admin` and the password is `ruddervirt`.
2. If the setup menu asks for a new hostname or a new password, set them. You cannot skip the hostname.
3. Select `configure` and set the configuration.

## Hardware requirements

| Component | Minimum | Recommended |
| --- | --- | --- |
| CPU | Bare-metal x86_64 with VT-x/AMD-V | Modern multi-core x86_64 server CPU with VT-x/AMD-V |
| Memory | 8 GB RAM | 128 GB RAM or more |
| Storage | 100 GB SSD | 1 TB NVMe or more |
| Network | 1 GbE with internet access | 10 GbE private network (multi-node setups) |

Rudder Virt OS does not run inside another VM (nested virtualization). You can use an external SAN instead of local disks.

## License

The source code and the templates in this repository use the GNU General Public License v3.0 (GPL-3.0-only). See LICENSE.

The installer ISO includes Fedora CoreOS and other third-party components. Each of those components keeps its own license.
