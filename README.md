<div align="center">

<img src="https://raw.githubusercontent.com/vhco-pro/.github/main/profile/assets/stackweaver.png" alt="Stackweaver" width="150" />

# Stackweaver MCP Server

[![Release](https://github.com/vhco-pro/stackweaver-mcp/actions/workflows/release.yml/badge.svg)](https://github.com/vhco-pro/stackweaver-mcp/actions/workflows/release.yml)
[![Latest Release](https://img.shields.io/github/v/release/vhco-pro/stackweaver-mcp?sort=semver)](https://github.com/vhco-pro/stackweaver-mcp/releases/latest)
[![CodeQL](https://github.com/vhco-pro/stackweaver-mcp/actions/workflows/codeql.yml/badge.svg)](https://github.com/vhco-pro/stackweaver-mcp/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/vhco-pro/stackweaver-mcp/badge)](https://scorecard.dev/viewer/?uri=github.com/vhco-pro/stackweaver-mcp)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)
[![Docs](https://img.shields.io/badge/docs-stackweaver.sh-0ea5e9)](https://stackweaver.sh/docs)

The read-only MCP server for the [Stackweaver](https://stackweaver.sh) DevOps platform.

</div>

This is the public release repository for the Stackweaver MCP server. It is published from the Stackweaver source tree on every release. See the [release sync architecture](https://stackweaver.sh/docs/security/sync-architecture) for how releases are built, signed, and mirrored here.

## Overview

`stackweaver-mcp` runs on your machine and connects an MCP host, such as an AI coding assistant, to a Stackweaver installation over stdio. It offers one read-only tool for each read the installed Stackweaver API marks for AI use: workspaces, runs, drift, plan changes, logs, Ansible inventories and jobs. It sends only reads, with a `tfe-` token you provide, and sees only what that token may read.

## Usage

Each release attaches static binaries for Linux, macOS and Windows on amd64 and arm64, a `SHA256SUMS` file and a build provenance attestation. Verify a download with:

```bash
sha256sum -c SHA256SUMS --ignore-missing
gh attestation verify stackweaver-mcp_<version>_linux_amd64.tar.gz --repo vhco-pro/stackweaver-mcp
```

See the [Stackweaver documentation](https://stackweaver.sh/docs) for host configuration, the recommended token and how to revoke access.

## License

Apache License 2.0. See [LICENSE](LICENSE) for details.
