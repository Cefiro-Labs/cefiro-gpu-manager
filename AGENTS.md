# AGENTS.md

Guide for AI agents (Claude Code, Codex, etc.) working in this repository.

Cefiro GPU Manager is a web panel for Intel Arc Pro B50, B60, B65, B65 Super and B70 cards on Linux. It runs as root on the machine that
holds the card, so a mistake can cost somebody their card or their host. Go with the standard library only, and Svelte 5
with TypeScript.

`docs/manual.md` and `docs/manual.es.md` say the same in English and Spanish: update both when visible behavior changes. The
README is only the cover page.

## Never

- Run or offer `igsc arbsvn commit`, `--allow-downgrade` or `--force`, or write to the SPI flash or MTD.
- Kill `igsc` or `fwupd` while they write, or let the app stop in the middle of a write.
- Replace FWDATA without saying in sight what is lost. Tell images apart by SHA-256, not by version.
- Move a card between `xe` and `vfio-pci` while the machine runs, or use `vfio-pci.ids=`.
- Set `sriov_numvfs` to 0 or unbind a device that somebody holds.
- Install anything, or write to a card, without the person approving the plan. Downloading by itself is fine.
- Put Intel's firmware or drivers in the repository or in the image.

`cefiro-gpu-manager.off=1` on the kernel line must always cancel what Cefiro does at boot.

## Finding your way

```
cmd/cefiro-gpu-manager  serve, provision (the boot service), health, version
internal/host           the only door to the machine: /sys, /etc, commands
internal/sim            simulated machine and card, for the demo and the tests
internal/plan           plans that can be reviewed, and how they are carried out
internal/fwimage        reads firmware images
internal/downloads      what is looked for and downloaded by itself (internal/origin checks who signed it)
internal/{firmware,sriov,guests,telemetry,tuning,boot,doctor}
internal/server         the API (docs/API.md) and the web page
web                     the UI (docs/DESIGN.md)
```

## How much to check

- Run the tests for what you changed once while working, and run the full Go, Svelte and smoke checks once at the end.
  Don't benchmark, compare old and new, or re-run passing tests unless asked.
- Check as much as you need to for hard-to-reproduce bugs or risky changes. Risky here means anything touching
  `internal/host`, `internal/firmware`, `internal/fwimage`, `internal/origin`, `internal/plan`, `internal/boot`,
  `internal/sriov` or privileged container/installer paths.
- For performance work, measure first, fix the biggest bottleneck, keep a change only if it is clearly faster with all
  tests passing, and report before/after numbers.
- For visible changes in `web/`, inspect the rendered UI directly (browser tests and screenshots in demo mode), checking
  layout, clipping, and English/Spanish text parity. For larger UI changes, get a rough version working end to end, then
  have a fresh subagent critique it (2 rounds max unless asked for more). When working from screenshots or specs,
  compare sources directly and flag anything that doesn't match up.
- Do independent thinking: check findings or objections from other agents, bots or reviews against the code before
  acting, and don't stop over an objection that doesn't hold. Keep key rules in this file rather than relying on another
  agent to relay them.
- Do what was asked. When requirements change midway, keep untouched parts and existing pass criteria intact unless
  explicitly changed. List unrelated improvements you notice at the end and leave them alone.
- Before starting a non-trivial task, state in a sentence or two what you plan to do. Give a brief update when starting
  a major part of the work, changing plan, or launching something slow (Docker builds, smoke tests). At the end, call
  out what is still weak or what you could not check — always distinguish simulated (`internal/sim`) verification from
  real B50/B60/B65/B65 Super/B70 hardware.

## Workflow

Work on a branch and open a pull request against `main`; do not push directly to `main`.

## Commands

```bash
docker run --rm -v "$PWD":/src -w /src golang:1.27-alpine go test ./...
docker run --rm -v "$PWD/web":/web -w /web node:24-alpine sh -c 'npm ci && npm run check && npm run build'
docker build -t cefiro-gpu-manager . && docker/smoke.sh cefiro-gpu-manager
docker build --platform linux/amd64 --target native --output bin .   # only the programs, without a container
```

How to run the browser tests is at the top of `web/test/ui.test.mjs`. CI also checks `gofmt` and `go vet`.

## Releasing

1. Change `VERSION` at the top of the `Dockerfile` and write `docs/releases/vX.Y.Z.md`, in English.
2. Once that is on `main` and its checks pass, push the tag `vX.Y.Z`.

`release.yml` checks everything again, publishes the image for amd64 and arm64 and creates the release with those notes.

## Texts

- Every text of the UI is in Spanish and English and says the same in both: plain, without exclamation marks, and claiming
  nothing that isn't known.
- What somebody may lose is always in sight. The rest goes behind the “?”.
- For the person they are “partitions”. “VF” is for logs, commands and technical data.
- Nothing takes a hypervisor for granted: machines go by their names.
