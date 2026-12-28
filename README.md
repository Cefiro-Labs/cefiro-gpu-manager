<h1 align="center">
  <img src="assets/icon.svg" alt="Cefiro GPU Manager icon" width="96" height="96">
  <br>Cefiro GPU Manager
</h1>

<p align="center">
  Firmware, SR-IOV partitions and monitoring for Intel Arc Pro B50, B60, B65, B65 Super and B70 on Linux, from your browser.
</p>

<p align="center">
  <a href="https://github.com/Cefiro-Labs/cefiro-gpu-manager/actions/workflows/checks.yml"><img src="https://img.shields.io/github/actions/workflow/status/Cefiro-Labs/cefiro-gpu-manager/checks.yml?branch=main&style=flat&logo=githubactions&logoColor=white&label=CI" alt="CI"></a>
  <a href="https://github.com/Cefiro-Labs/cefiro-gpu-manager/releases/latest"><img src="https://img.shields.io/github/v/release/Cefiro-Labs/cefiro-gpu-manager?style=flat&logo=github&color=2563EB" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/Cefiro-Labs/cefiro-gpu-manager?style=flat&color=0F766E" alt="License"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/Cefiro-Labs/cefiro-gpu-manager?style=flat&logo=go&logoColor=white&color=00ADD8" alt="Go version"></a>
  <img src="https://img.shields.io/badge/Svelte-FF3E00?style=flat&logo=svelte&logoColor=white" alt="Svelte">
  <img src="https://img.shields.io/badge/Linux-6.17%2B-374151?style=flat&logo=linux&logoColor=white" alt="Linux 6.17+">
  <a href="https://github.com/Cefiro-Labs/cefiro-gpu-manager/pkgs/container/cefiro-gpu-manager"><img src="https://img.shields.io/badge/GHCR-cefiro--gpu--manager-1D4ED8?style=flat&logo=docker&logoColor=white" alt="GHCR image"></a>
  <a href="https://www.bestpractices.dev/projects/18719"><img src="https://www.bestpractices.dev/projects/18719/badge" alt="OpenSSF Best Practices"></a>
</p>

<p align="center">
  <a href="https://gpu-manager.cefiro.io">Website</a>
  ·
  <a href="#about">About</a>
  ·
  <a href="#install">Install</a>
  ·
  <a href="https://github.com/Cefiro-Labs/cefiro-gpu-manager/releases/latest">Releases</a>
  ·
  <a href="docs/manual.md">Manual</a>
  ·
  <a href="docs/manual.es.md">Manual en español</a>
  ·
  <a href="#building">Building</a>
</p>

<p align="center">
  <img src="docs/images/cefiro-gpu-manager.png" alt="The overview of Cefiro GPU Manager: a simulated Arc Pro B50 split among three virtual machines, with its load, temperature, power and fan" width="900">
</p>

## About

Cefiro GPU Manager is a web panel that runs in a Docker container on the machine that holds the card. It updates the
firmware, splits the card among your virtual machines with SR-IOV, decides what the card does at boot and shows what
it is doing.

Every change is shown before it happens: **what changes, what is lost, the exact commands and how to undo it**. You can
update only the parts of the firmware you want and keep the rest, such as the “golden” configuration of a B50 with 24
partitions.

It doesn't depend on any hypervisor. It recognizes the machines of Proxmox VE, libvirt, TrueNAS and Unraid, and those of
others based on QEMU while they are running.

> [!WARNING]
> Monitoring and partitions have been tested on a real B50. **Writing firmware has not yet**: only against a simulated card
> and with Intel's real images. Start in read-only mode, and copy the card's memory before writing firmware.

## Features

|  |  |
|---|---|
| **Firmware** | Ready-made profiles or each of the four parts on its own, with what you gain and lose. The golden is recognized by its fingerprint and protected. |
| **Partitions** | Memory and GPU time split among your virtual machines, from an example or by hand. |
| **Boot** | The card on the host, split, or reserved whole for one VM, with the kernel options each case needs. |
| **Monitor** | Temperature, power, clock, fan, memory and load by engine and partition, the system's logs explained, and `/metrics` for Prometheus. |
| **Performance** | A goal, such as staying under a temperature, or power, clock, fan and limits by hand. |
| **Downloads** | New signed firmware and the driver for Windows VMs, downloaded by itself and never installed by itself. |
| **Diagnostics** | The known problems of these cards on Linux, and how to solve them. |

## Install

On the machine that holds the card, with Docker 25 or later and Linux 6.17 or later to split it:

```bash
mkdir cefiro-gpu-manager && cd cefiro-gpu-manager
curl -fsSLO https://github.com/Cefiro-Labs/cefiro-gpu-manager/releases/latest/download/docker-compose.yml
echo CEFIRO_GPU_MANAGER_READONLY=1 > .env     # read-only until you change it
docker compose up -d
docker compose logs cefiro-gpu-manager        # the first-start password is here
```

Open `http://<host-ip>:8650`. When you want to make changes, set `CEFIRO_GPU_MANAGER_READONLY=0` in `.env` and run
`docker compose up -d` again.

> [!CAUTION]
> **Whoever gets into this panel is root on your host**: the container is privileged. Never expose it directly to the internet.

There is a [compose file for TrueNAS](deploy/truenas-compose.yaml), and each
[release](https://github.com/Cefiro-Labs/cefiro-gpu-manager/releases/latest) has an installer without Docker.
[`.env.example`](.env.example) has the settings you can change.

### Try it without a card

```bash
docker run --rm -p 8650:8650 -e CEFIRO_GPU_MANAGER_DEMO=1 ghcr.io/cefiro-labs/cefiro-gpu-manager
```

Everything is simulated: a golden B50 split among three machines, and a B60.

## Manual

The [manual](docs/manual.md) covers the settings, what goes out to the internet, what to know about these cards and what
to do if the host doesn't boot. It is also [in Spanish](docs/manual.es.md).

## Building

```bash
docker compose up -d --build               # build it and run it
docker build -t cefiro-gpu-manager .       # only the image
docker/smoke.sh cefiro-gpu-manager         # check it
docker run --rm -v "$PWD":/src -w /src golang:1.27-alpine go test ./...
```

The code's architecture and conventions are in [AGENTS.md](AGENTS.md), the API in [docs/API.md](docs/API.md) and the
design in [docs/DESIGN.md](docs/DESIGN.md).

## Contributing & Security

Issues and pull requests are welcome: see [CONTRIBUTING.md](CONTRIBUTING.md) for testing and submission requirements, and [CHANGELOG.md](CHANGELOG.md) for release notes. To report a security vulnerability privately, follow [SECURITY.md](SECURITY.md).

## License

Cefiro GPU Manager is distributed under the [Apache License 2.0](LICENSE). The image includes software under other
licenses: Alpine Linux packages, Intel's igsc and MeTee, 7-Zip, Svelte and the Geist and IBM Plex fonts. Their texts are
in `/usr/share/licenses`, except those of Alpine's packages.

Not affiliated with Intel. The firmware belongs to Intel: it isn't in this repository or in the image, and is downloaded from
Intel's servers or from LVFS.
