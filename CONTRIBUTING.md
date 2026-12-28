# Contributing to Cefiro GPU Manager

Thank you for your interest in contributing to **Cefiro GPU Manager**.

## Issues & Feature Requests

- **Bug reports and feature requests:** Open a [GitHub issue](https://github.com/Cefiro-Labs/cefiro-gpu-manager/issues) including your Cefiro GPU Manager version, Linux kernel version, GPU model (B50/B60/B65/B65 Super/B70), hypervisor (if any), and redacted logs.
- **Security vulnerabilities:** Please follow [SECURITY.md](SECURITY.md) instead of opening a public issue.

## Pull Requests

- Work on a feature or fix branch and open a pull request against `main`.
- Keep changes focused, preserve the safety invariants in [`AGENTS.md`](AGENTS.md), and update both [`docs/manual.md`](docs/manual.md) and [`docs/manual.es.md`](docs/manual.es.md) when user-facing behavior changes.
- By submitting a contribution, you agree that it is licensed under the terms of the [Apache License 2.0](LICENSE).
- **Testing policy:** New functionality and bug fixes must come with automated tests covering the changed behavior (Go unit/simulation tests and/or browser UI tests). A pull request that changes behavior without tests will be asked for them.

## Local Checks

Before submitting a pull request, run the same checks CI enforces:

```bash
docker run --rm -v "$PWD":/src -w /src golang:1.27-alpine sh -euc '
  test -z "$(gofmt -l cmd internal web/embed.go | tee /dev/stderr)"
  go vet ./...
  go test ./...
'
docker run --rm -v "$PWD":/src -w /src golang:1.27 sh -euc '
  go run golang.org/x/vuln/cmd/govulncheck@latest ./...
'
docker run --rm -v "$PWD/web":/web -w /web node:24-alpine sh -euc 'npm ci && npm run check && npm run build && npm audit --audit-level=high'
docker build -t cefiro-gpu-manager . && docker/smoke.sh cefiro-gpu-manager
```

Architecture notes, safety rules, and browser test instructions (`web/test/ui.test.mjs`) are documented in [`AGENTS.md`](AGENTS.md), [`docs/API.md`](docs/API.md), and [`docs/DESIGN.md`](docs/DESIGN.md).
