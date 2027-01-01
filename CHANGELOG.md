# Changelog

All notable changes to Chaosd will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Changed

- Reduce release archive and Docker image sizes. Chaosd now handles file operations without the standalone `FileTool`, and `PortOccupyTool` reserves a TCP port without serving HTTP. [#324](https://github.com/chaos-mesh/chaosd/pull/324)
- Upgrade bundled `tproxy` to v0.6.0 and keep HTTP faults active after Chaosd sends the proxy configuration. The bundled binary requires glibc 2.34 or newer. [#325](https://github.com/chaos-mesh/chaosd/pull/325)
- Run host network operations directly in Chaosd, dropping Kubernetes and container runtime dependencies from the binary. Upgrade the remaining shared Chaos Mesh packages to v2.8.10. [#326](https://github.com/chaos-mesh/chaosd/pull/326)
- Reject unknown JSON fields in HTTP attack creation requests with `400 Bad Request`.

### Removed

- Remove the unused Go packages `pkg/container` and `pkg/crclient` and the gRPC helpers in `pkg/utils`. [#326](https://github.com/chaos-mesh/chaosd/pull/326)

### Fixed

- Include `ebtables` and `procps` in the Docker image so HTTP faults can use `ebtables-legacy` and `sysctl`. [#325](https://github.com/chaos-mesh/chaosd/pull/325)
- Support absolute `/etc/resolv.conf` symlinks and preserve the hosts backup if resolver recovery fails so a combined DNS experiment can be retried. [#326](https://github.com/chaos-mesh/chaosd/pull/326)
- Keep traffic control rules with different source ports in separate filter groups. [#326](https://github.com/chaos-mesh/chaosd/pull/326)
- Preserve original file permissions, symlink targets, and backup cleanup during file `modify` and `append` attacks.
- Reap exited `tproxy` child processes in server mode and treat already-exited HTTP proxy processes as recovered.
- Synchronize and clean up disk server command pools to prevent concurrent map panics and leaks.
- Execute `virsh` and Byteman helpers directly without shell interpolation in VM and JVM faults.

## [1.7.1] - 2026-12-22

### Changed

- Require positive finite durations for network `down` and `flood` (at least `10ms` for `flood`), `0 < percent <= 100` for network `loss`/`corrupt`/`duplicate`, and valid `0–65535` port filters. [#319](https://github.com/chaos-mesh/chaosd/pull/319), [#322](https://github.com/chaos-mesh/chaosd/pull/322)
- Validate Redis `cache-limit` sizes (`0` removes the limit) and reject percentages that evaluate to less than 1 byte. [#319](https://github.com/chaos-mesh/chaosd/pull/319)
- Trim surrounding whitespace in structured CLI and HTTP inputs while keeping numbers and units together, and treat empty optional strings, JSON `null`, and `options: []` in memory stress as unset. [#321](https://github.com/chaos-mesh/chaosd/pull/321), [#322](https://github.com/chaos-mesh/chaosd/pull/322)

### Fixed

- Run timed network `down` asynchronously so HTTP and CLI calls return promptly, validate interface names, and stop pending restoration on early recovery. [#320](https://github.com/chaos-mesh/chaosd/pull/320)
- Preserve `fallocate: false` and `flushConfig: false` when serialized from Go clients, and report Redis Sentinel shutdown failures. [#322](https://github.com/chaos-mesh/chaosd/pull/322)
- Parse integer JVM latency in base 10, record the JVM action in experiment metadata, and allow default filter flags (`--limit=0`, `--asc=false`) with `search <uid>`. [#322](https://github.com/chaos-mesh/chaosd/pull/322)

## [1.7.0] - 2026-12-20

### Changed

- Recover active network experiments before upgrading from v1.6.0 so rule replay has complete stored metadata. [#310](https://github.com/chaos-mesh/chaosd/pull/310), [#317](https://github.com/chaos-mesh/chaosd/pull/317)
- Apply defaults only to omitted parameters, reject extra CLI positional arguments (use `--flag=false`), and disallow combining a `search` UID with list filters. [#315](https://github.com/chaos-mesh/chaosd/pull/315), [#316](https://github.com/chaos-mesh/chaosd/pull/316)
- Require valid UUIDs for supplied experiment UIDs and prevent reusing an active UID; omit `uid` to auto-generate one. [#310](https://github.com/chaos-mesh/chaosd/pull/310), [#312](https://github.com/chaos-mesh/chaosd/pull/312), [#315](https://github.com/chaos-mesh/chaosd/pull/315)
- Require explicit `load` and `workers` for CPU stress, and switch memory stress to a fixed total byte `size`, `workers`, and `time` using `memStress` v0.4.0. [#308](https://github.com/chaos-mesh/chaosd/pull/308), [#317](https://github.com/chaos-mesh/chaosd/pull/317)
- Standardize Go durations across faults and scheduled runs, and tighten required/exclusive parameter checks across process, clock, disk, HTTP, JVM, Kafka, Redis, and file attacks. [#309](https://github.com/chaos-mesh/chaosd/pull/309), [#315](https://github.com/chaos-mesh/chaosd/pull/315), [#316](https://github.com/chaos-mesh/chaosd/pull/316)

### Fixed

- Isolate `network dns` edits in `/etc/hosts` and `/etc/resolv.conf`, hash full UIDs for ipsets, and replay active network rules in order across coexisting experiments. [#310](https://github.com/chaos-mesh/chaosd/pull/310), [#316](https://github.com/chaos-mesh/chaosd/pull/316), [#317](https://github.com/chaos-mesh/chaosd/pull/317)
- Persist independent recovery snapshots per scheduled run and treat exited `PortOccupyTool` processes as recovered. [#288](https://github.com/chaos-mesh/chaosd/pull/288), [#292](https://github.com/chaos-mesh/chaosd/pull/292), [#306](https://github.com/chaos-mesh/chaosd/pull/306)
- Isolate CLI flag defaults per subcommand and enforce canonical experiment `kind` per HTTP attack route. [#309](https://github.com/chaos-mesh/chaosd/pull/309), [#316](https://github.com/chaos-mesh/chaosd/pull/316)
- Disable HTTP `request` connection reuse by default, authenticate Redis Sentinel `FLUSHCONFIG`, preserve sub-second Redis expirations via `PEXPIRE`, and roll back `kafka fill` configs on reload failure. [#309](https://github.com/chaos-mesh/chaosd/pull/309), [#315](https://github.com/chaos-mesh/chaosd/pull/315), [#317](https://github.com/chaos-mesh/chaosd/pull/317)

## [1.6.0] - 2026-11-05

### Changed

- Update the embedded Chaos Mesh modules to v2.8.7 and refresh dependency compatibility pins.
- Stop publishing rolling `chaosd-latest-linux-*` archives from `main`. Versioned release archives remain available.

### Fixed

- Enable file and host fault creation through the HTTP API. [#294](https://github.com/chaos-mesh/chaosd/pull/294)
- Restore Kafka fault creation through the HTTP API and record the requested action in experiment metadata. [#296](https://github.com/chaos-mesh/chaosd/pull/296)
- Return success for repeated recovery requests after an experiment is already destroyed. [#298](https://github.com/chaos-mesh/chaosd/pull/298)
- Restore the `--workers` (`-w`) flag for `chaosd attack stress mem`.

## [1.5.0] - 2026-10-20

### Changed

- Upgrade Go to 1.27.2 and refresh core runtime dependencies and bundled fault injection tools. [#277](https://github.com/chaos-mesh/chaosd/pull/277), [#278](https://github.com/chaos-mesh/chaosd/pull/278)
- Make Docker builds self-contained and include the required runtime utilities and helper tools. Newly built release archives require glibc 2.34 or later. [#281](https://github.com/chaos-mesh/chaosd/pull/281), [#284](https://github.com/chaos-mesh/chaosd/pull/284)

### Fixed

- Restore HTTP fault creation through the HTTP API. [#280](https://github.com/chaos-mesh/chaosd/pull/280)
- Honor disk read and write durations instead of allowing workloads to continue past their deadlines. [#280](https://github.com/chaos-mesh/chaosd/pull/280)
- Correct experiment history ordering, support scheduled experiment searches, and fix SQLite schema index conflicts. [#279](https://github.com/chaos-mesh/chaosd/pull/279)
- Accept valid Redis key expiration options and percentage-based cache limits. [#280](https://github.com/chaos-mesh/chaosd/pull/280)
- Report recovery failures for non-recoverable faults instead of returning success. [#280](https://github.com/chaos-mesh/chaosd/pull/280)

[Unreleased]: https://github.com/chaos-mesh/chaosd/compare/v1.7.1...HEAD
[1.7.1]: https://github.com/chaos-mesh/chaosd/compare/v1.7.0...v1.7.1
[1.7.0]: https://github.com/chaos-mesh/chaosd/compare/v1.6.0...v1.7.0
[1.6.0]: https://github.com/chaos-mesh/chaosd/compare/v1.5.0...v1.6.0
[1.5.0]: https://github.com/chaos-mesh/chaosd/compare/v1.4.1...v1.5.0
