# Cefiro GPU Manager manual

Web panel for **Intel Arc Pro B50, B60, B65, B65 Super and B70** cards on Linux. It runs in a Docker container and manages the host
the card is in. [Español](manual.es.md)

It does not depend on any hypervisor. It recognises the machines of Proxmox, libvirt (virt-manager, Cockpit), TrueNAS
and Unraid, and those of any other one based on QEMU, such as Incus, while they are running.

- **Firmware:** ready-made profiles (most flexible, newest, stable) or your own choice, with each of the four parts apart.
  It tells you beforehand what you gain and what you lose. It recognises the B50's “golden” FWDATA, the one with 24
  partitions, by its fingerprint and protects it, from `fwupd` too.
- **Downloads:** looks every day for new firmware, checks who signed it and downloads what suits your cards, and the driver
  for the Windows VMs too. It never installs it or writes it by itself. It can be turned off.
- **Partitions (SR-IOV):** splits the memory and the GPU time among your virtual machines, from an example or by
  hand.
- **Boot:** decides whether the card stays on the host (`xe`), is split, is reserved whole for one VM (`vfio-pci`) or
  is left alone, and which kernel options suit each case. It takes effect at the next boot and can always be undone.
- **Monitor:** temperature, power, clock, fan, memory and load by engine and by partition. Also at `/metrics` for
  Prometheus. Another tab has what the system has written about the card (kernel, VMs, fwupd), with what each line means.
- **Performance:** choose a goal (stay under a temperature, less heat, use less power) or adjust temperature, power,
  fan and clock by hand. If your machine lacks something that a setting takes, it says what it is and how to get it.
  Cefiro itself can keep the temperature down by lowering the power, with no patch and no special firmware.
- **Diagnostics:** looks for the known problems of these cards and explains how to solve them.

It takes into account who makes the board. Those of ASRock, Sparkle, Gunnir, Maxsun and others carry their own configuration
data, and two boards can hold different contents under the same version number. It only offers images signed for yours, and
if none is published, it says so.

Every change is shown before it happens: what changes, what is lost, the exact commands and how to undo it.

> **Status:** monitoring and partitions have been tested with a real B50 on TrueNAS. **Writing firmware has not yet:** only
> against a simulated card and with Intel's real images. Start in read-only mode, and copy the card's memory before writing
> firmware.

## Try it without a card

```sh
docker run --rm -p 8650:8650 -e CEFIRO_GPU_MANAGER_DEMO=1 ghcr.io/cefiro-labs/cefiro-gpu-manager
```

Open <http://localhost:8650>. It is a simulated host with a golden B50 split among three machines and a B60. To see it as on
your system, replace the `1` with `proxmox`, `truenas`, `unraid`, `debian`, `fedora`, `suse` or `arch`.

## Getting around the panel

- The header shows the host and, on pages for a single card, its model and PCI address. If you have more than one
  card, select one in the header. **Demo** identifies a simulated host. On small screens, open the menu to see the host.
  Use **History and settings** to change the language and theme. On large screens you can also do this in the header.
  The first press of Tab lets you skip to the content.
- **Overview** lists failures before warnings. Select a row to open the relevant section for the affected card.
  **Diagnostics** has the full list. When there is room, the live figures include charts for the last five minutes,
  each with its own scale. When names do not fit in the memory bar, they appear in a legend.
- In **Monitor → Readings**, choose a period and use the pointer or the left and right arrow keys on a chart to
  inspect its values. Escape closes the details. Select a name in the legend to see just that series and select
  it again to see them all. Open **Logs** to read system messages.
- Before applying a plan, check the host and, where applicable, the card's PCI address in the plan header.

## Install it

You need Linux 6.17 or later to split the card (7.1 or later is the most comfortable). Red Hat and the systems derived from it
keep an older number and add newer drivers to it: Cefiro looks at what your kernel brings, not only at its number.

```sh
curl -fsSLO https://github.com/Cefiro-Labs/cefiro-gpu-manager/releases/latest/download/docker-compose.yml
echo CEFIRO_GPU_MANAGER_READONLY=1 > .env
docker compose up -d
docker logs cefiro-gpu-manager      # the first-start password is here
```

Open `http://<host-ip>:8650`.

1. With `CEFIRO_GPU_MANAGER_READONLY=1` in `.env` you see everything and can review the plans, but nothing is changed. Leave it
   like that the first time.
2. Look at **Diagnostics**.
3. Set it to `0`, run `docker compose up -d` again and make a copy from **Firmware**.

To update, `docker compose pull` and `docker compose up -d`. Your settings, firmware and copies stay in `data/`.

**Whoever gets into this panel is root on your host.** The container needs `privileged` and `pid: host` to load
drivers, write to `/sys` and run the system's tools. Do not expose it to the internet.

On TrueNAS use [`deploy/truenas-compose.yaml`](../deploy/truenas-compose.yaml). To install it without Docker, download the
`linux-amd64` file of the [latest release](https://github.com/Cefiro-Labs/cefiro-gpu-manager/releases/latest) and run its `install.sh`.

Cefiro recognises the system and uses its own tools:

| System | How it changes the boot | Who it asks for a newer kernel or files |
|---|---|---|
| Proxmox VE, Debian, Ubuntu | GRUB or systemd-boot, with initramfs-tools or dracut | apt |
| Fedora, Red Hat, AlmaLinux, Rocky, CentOS Stream | grubby and dracut | dnf |
| openSUSE, SUSE Linux Enterprise | GRUB and dracut. Not yet with the entries of `sdbootutil` | zypper |
| Arch and derivatives | GRUB or systemd-boot, with mkinitcpio or dracut | pacman |
| TrueNAS, Unraid | The settings of the system itself | Nobody: they come with the system |

On systems that are updated whole, such as Fedora CoreOS, Silverblue or openSUSE MicroOS, it cannot change the boot yet. Its
page says so, and everything else works.

| Variable | What for |
|---|---|
| `CEFIRO_GPU_MANAGER_READONLY=1` | Look without being able to change anything. A value that is not understood counts as `1`; to turn it off, `0` or empty |
| `CEFIRO_GPU_MANAGER_PASSWORD` | Set the password (10 characters or more). It only counts when its value changes: if you change the password later in the web page, that one stands. If you forget it, put another value here or delete `auth.json` from the data folder, and restart Cefiro |
| `CEFIRO_GPU_MANAGER_DOWNLOADS` | Until you change it in the panel, the download mode can be `auto` (auto-download, the default), `notify` (notify only) or `off` (disabled) |
| `CEFIRO_GPU_MANAGER_LISTEN` | Address and port, `:8650` by default |
| `CEFIRO_GPU_MANAGER_HOSTS` | Additional DNS names for the panel, separated by commas, without ports. For example, `gpu.example.test,gpu.lan` |
| `CEFIRO_GPU_MANAGER_TLS=1` | HTTPS; uses `tls.crt` and `tls.key` from the data folder, or creates them if neither is there |
| `CEFIRO_GPU_MANAGER_DATA` | Data folder: configuration, firmware, copies and history. It cannot be `/etc/cefiro-gpu-manager`, which belongs to the boot service |
| `CEFIRO_GPU_MANAGER_HOST_DATA` | TrueNAS: a dataset for the boot service, root's alone and not shared |
| `CEFIRO_GPU_MANAGER_DEMO=1` | Simulated machine; instead of `1` it can be the name of a system, such as `proxmox` |

## Good to know

- **Opening the panel by name.** IP addresses, `localhost`, the name of the machine running the process and the listen
  name work by default. In Docker that machine name can be the container ID. Set `CEFIRO_GPU_MANAGER_HOSTS` for other
  names, including the name you use through a reverse proxy. Have the proxy pass the original `Host` header with its port.
  An unrecognised name returns HTTP 421. For a custom port, use the same `--listen` value with `serve` and `health`.
- **Before applying a plan**, check that the host processes are visible to Cefiro. If it cannot check who is using a
  partition, it will not remove it. If the card or the saved decision changed since review, make a fresh plan.
- **If a job reports that the boot service has not received a change**, the decision is saved locally. Cefiro will
  retry the copy. Check the boot settings before restarting. A failed job can have changed the running card.
- **Cooling at startup.** If a saved fan curve needs thermal protection, Cefiro skips that curve when it cannot
  confirm that the protection is active. Recovery mode also suspends automatic temperature control.
- **Editing partitions.** Changing the normal turn preserves unlimited turns. In that case, one machine can keep
  the others from using the GPU. Cefiro warns you and omits the time shares and estimated worst-case wait.
  Redistribute memory if a new partition has none. A job finished in another tab leaves your draft in place.

- **What goes out to the internet.** With downloads on, Cefiro asks `cdn.fwupd.org` (LVFS) once a day, and downloads from
  `fwupd.org` and `downloadmirror.intel.com`. Those servers see the IP address of your connection and the version of
  Cefiro. If you also turn on “Intel drivers”, it looks on `dsadata.intel.com` too; it comes turned off because the terms of
  that site restrict automatic queries. Intel's installer for Windows takes about 900 MB.
- **A Windows driver may change the firmware.** In a VM that has the whole card, Intel's installer updates the firmware
  without asking, and a golden may go from 24 partitions to 2. Cefiro only offers the driver to the VMs with a partition.
- **B65 and B65 Super share the same PCI identifier (`8086:e222`).** While `xe` drives the card and it is awake, Cefiro tells
  a B65 Super apart from its higher boost clock or sustained power limit (250 W and up, instead of 200 W) and remembers it
  while the card sleeps. Without `xe` (for instance, when reserved whole for a VM with no previous reading), it shows as a B65.
- **24 partitions and 48 GB.** That is 24 windows of 2 GB of address space, not memory. The B50 has 16 GB, and that
  is what gets split.
- **There are two different FWDATA 203.37 for the B50:** the golden one (24 partitions and, as several owners tell, no
  slowdown at 60 °C; Intel has not confirmed it) and the public one (2 partitions). That is why they are told apart here by
  SHA-256 and not by version. Going from the public 203.37 to the golden takes two steps, because one cannot be written over
  another with the same number: Cefiro goes through 203.41 first.
- **No firmware unlocks the clock, the power or the fan.** The clock can be adjusted with any of them. The power can be
  lowered with any of them from Linux 6.17 on, and never raised above its value at boot (70 W on the B50), although the golden
  declares 84. Fan control comes with Linux 7.5. Changing the card's own temperature limit takes an unofficial kernel patch
  and, on the B50, the golden as well. Keeping it cool does not take that: Cefiro can watch it while it is running.
- **Priority is a turn.** The hardware has no per-partition priorities: each one gets a longer or shorter turn, and
  one that rests gives its turn away.
- **The card never changes driver on the fly.** With ATS enabled that can hang the whole host, so the change is
  prepared and takes effect at the next boot.
- **New main firmware does not start with a reboot.** The machine must be off with the power cut for 30 seconds.
- **If the host does not boot properly,** add `cefiro-gpu-manager.off=1` to the kernel line: it cancels everything Cefiro does in
  that boot. On TrueNAS and Unraid it only skips splitting and tuning, because the system itself reserves the card.
  To give it back to the host, remove it from *Isolated GPU Device(s)* (TrueNAS) or delete `config/vfio-pci.cfg`
  from the USB drive (Unraid); if it has no driver, remove `xe.force_probe` from the kernel line.

Cefiro never runs `igsc arbsvn commit`, `--allow-downgrade` or `--force`, and never writes to the SPI flash.

## Development

Go (standard library only) and Svelte 5 with TypeScript.

```sh
docker run --rm -v "$PWD":/src -w /src golang:1.27-alpine go test ./...
docker run --rm -v "$PWD/web":/web -w /web node:24-alpine sh -c 'npm ci && npm run check && npm run build'
```

`docker compose up -d --build` builds it from the code and runs it. With the image built, `docker/smoke.sh
cefiro-gpu-manager` checks that it starts and has its tools. To take just the programs out, without a container:

```sh
docker build --platform linux/amd64 --target native --output bin .
```

`web/test` tests the UI in a browser; how to run it is at the top of `ui.test.mjs`.

The API is in [API.md](API.md). Not affiliated with Intel. The firmware belongs to Intel and is downloaded
from its servers or from LVFS.
