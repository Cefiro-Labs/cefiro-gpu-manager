# Changelog

All notable changes to **Cefiro GPU Manager** are documented here. Detailed release notes for every version live in [`docs/releases/`](docs/releases/) and on [GitHub Releases](https://github.com/Cefiro-Labs/cefiro-gpu-manager/releases). Security-relevant fixes are explicitly called out in each release entry.

## [v0.1.3] — 2026-12-26

- Clearer GPU status, five-minute trends, mobile layouts, keyboard navigation, and host/card identification during plan reviews across the web panel.
- **Safety, security & reliability fixes:** added `Host` header allowlisting (`CEFIRO_GPU_MANAGER_HOSTS`), re-validated plans and host process visibility before execution, hardened boot/symlink/firmware/shutdown handling, added OpenSSF Best Practices files and CI race/vulnerability checks, and sped up kernel journal filtering. See [`docs/releases/v0.1.3.md`](docs/releases/v0.1.3.md).

## [v0.1.2] — 2026-12-25

- Streamlined UI pages across Overview, Monitor, Logs, Partitions, Firmware, Boot, Performance, Downloads, Diagnostics, History & settings, and Login while keeping all safety warnings visible.
- **Safety, security & privacy fixes:** full codebase audit resolving safety, multi-distro boot, privacy, telemetry, server, and frontend bugs. See [`docs/releases/v0.1.2.md`](docs/releases/v0.1.2.md).

## [v0.1.1] — 2026-12-24

- Fixes from real Intel Arc Pro B50 hardware testing (partition priority display and scheduling tuning) and improved support across Linux distributions. See [`docs/releases/v0.1.1.md`](docs/releases/v0.1.1.md).

## [v0.1.0] — 2026-12-24

- Initial public release: web panel for Intel Arc Pro B50, B60, and B70 firmware inspection/updates, SR-IOV partitioning, boot configuration, telemetry (`/metrics`), diagnostics, and demo simulation mode. See [`docs/releases/v0.1.0.md`](docs/releases/v0.1.0.md).
