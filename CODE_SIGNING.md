# Code Signing Policy

relily's Windows binaries and installer are signed using a free code signing
certificate provided by [SignPath.io](https://signpath.io), issued by the
[SignPath Foundation](https://signpath.org) for open source projects.

## Official repository

The only official source of this project is:

https://github.com/skelterjohn/relily

Signed releases are published on that repository's
[Releases](https://github.com/skelterjohn/relily/releases) page. Binaries
obtained from anywhere else should not be trusted as official relily
releases.

## Signed artifacts

- `relily.exe` — the portable, standalone binary
- `relily-amd64-installer.exe` — the Windows NSIS installer

Both are built for `windows/amd64`.

## Build and signing process

- All builds that get signed are produced by the `release.yml` GitHub
  Actions workflow in this repository, running exclusively on
  GitHub-hosted runners.
- The workflow is triggered only by publishing a GitHub Release.
- No other workflow, branch, or environment is authorized to submit
  signing requests for this project.
- Signing requests are submitted to SignPath via the
  `release-signing` policy.

## Release approval

John Asmuth ([@skelterjohn](https://github.com/skelterjohn)) is the sole
maintainer of this project and is the only person who creates and publishes
GitHub Releases, which is what triggers a signing build.

## Privacy

This project's CI collects no personal data beyond what GitHub Actions logs
by default (workflow run metadata). No telemetry is built into relily
itself.

---

Free code signing provided by [SignPath.io](https://signpath.io),
certificate by [SignPath Foundation](https://signpath.org)
