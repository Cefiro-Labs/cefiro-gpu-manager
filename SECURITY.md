# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in Cefiro GPU Manager (including authentication or session handling, privilege boundaries, firmware origin or signature verification, command construction, or host boot/SR-IOV operations), please report it privately using either:

- **GitHub Private Vulnerability Reporting:** [Open a private security advisory](https://github.com/Cefiro-Labs/cefiro-gpu-manager/security/advisories/new)
- **Email:** `security@cefiro.io`

Please include:

- A clear description of the issue and the affected component or file path.
- Steps to reproduce or a minimal proof of concept.
- Your assessment of potential impact (for example, authentication bypass, command injection, unverified firmware execution, or unintended host modification).

Please do not open public GitHub issues for undisclosed security vulnerabilities. We acknowledge reports within 2 business days, prioritize critical vulnerabilities for immediate remediation, and aim to resolve medium- and high-severity vulnerabilities well within 60 days.

## Security Model & Auditing Pointers

- **Host privilege boundary:** The container runs privileged on the machine holding the GPU so it can read sysfs, configure SR-IOV, and run firmware tooling. Never expose the panel directly to the internet; start in read-only mode (`CEFIRO_GPU_MANAGER_READONLY=1`).
- **Authentication and sessions (`internal/server/auth.go`, `internal/server/tls.go`):** First-start passwords are generated with `crypto/rand`, hashed with Go standard library `crypto/pbkdf2` (SHA-256 + per-password random salt), and compared in constant time via `crypto/subtle`. Session and API tokens come from `crypto/rand` and are stored as SHA-256 digests; cookies set `HttpOnly`, `SameSite=Strict`, and `Secure` over HTTPS (TLS via Go `crypto/tls` with ECDSA P-256 keys).
- **Firmware origin and integrity (`internal/origin/`, `internal/firmware/`, `internal/fwimage/`):** Intel firmware and Windows drivers are never bundled in the repository or image. Downloads occur over HTTPS from verified Intel/LVFS origins, images are identified by SHA-256 (never version alone) and verified for Authenticode signatures, and golden firmware fingerprints are protected. Destructive flags (`igsc arbsvn commit`, `--allow-downgrade`, `--force`, direct SPI/MTD writes) are never invoked.
- **Explicit plans and boot kill-switch (`internal/plan/`, `internal/boot/`):** Every host-modifying change presents the exact commands, impact, and rollback steps before requiring explicit user approval. Passing `cefiro-gpu-manager.off=1` on the Linux kernel command line always disables boot-time GPU provisioning.
