# Changelog

All notable changes to Chaosd will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Changed

- New experiments require a valid UUID when you supply `--uid` in the CLI or `uid` in the HTTP API. Omit it to generate a UUID automatically. Existing experiments remain searchable and recoverable by their original IDs.
- CPU stress now requires both `load` (1–100) and `workers` (nonzero) in the CLI and HTTP API. To retain the previous CLI defaults, pass `--load 10 --workers 1`.
- Memory stress requires a positive size without whitespace, such as `100MiB` or `25%`. Disk sizes must be positive and fit in a signed 64-bit byte count.
- Use Go durations such as `500ms` or `1m30s` for network `down` and `flood`, HTTP delays and JVM latency. Immediate `down` and `flood` still accept seconds and JVM latency still accepts integer milliseconds. Scheduled attacks require a positive duration except for HTTP `request`. Disk reads and writes require a positive duration when supplied.
- HTTP `request` requires a positive `count` in the API. The CLI still defaults to one request.
- Kafka `io` requires a broker host and port. Kafka `fill` and `io` require a readable configuration file. Only `fill` needs write access to its directory. Redis Sentinel stop and restart require a readable and writable configuration file and permission to create files in its directory. File creation and deletion accept exactly one file or directory.

### Fixed

- Network `dns` maps only the requested hostname and preserves aliases, comments, file ownership and permissions. Supply a hostname and a single IP address, a single DNS server address, or both. Only an explicit `dns-server` changes the resolver, including the former default `123.123.123.123`.
- DNS experiments can run together when they change separate files. Chaosd saves the resolver configuration before each change and keeps conflicting experiments out until recovery finishes.
- Starting or recovering network experiments preserves TCP exceptions, rule order, interfaces and bandwidth units. Experiments with UUIDs that share a prefix keep separate IP sets. The API returns HTTP 400 for conflicting traffic filters. Chaosd stops before replacing rules if legacy chains cannot be matched to their experiment.
- The CLI, HTTP service and scheduled jobs serialize network changes. The network API ignores conflicting `kind` values. Chaosd rejects reuse of an active network UID and finds the current experiment even after a clock rollback.
- Chaosd attempts to roll back failed network changes and stops future runs if scheduled recovery fails. Use `chaosd recover <UID>` to retry recovery or release a reservation interrupted before injection.
- Keep CLI defaults local to each action. Kafka `fill` defaults to 4096-byte messages and accepts `--config`. Network `down` requires its own duration and `delay` no longer inherits the partition direction.
- Default network `flood` to one parallel stream in the API. Timed floods require at least 10 ms. Immediate floods still allow `0` for an unlimited run. Validate iperf rates separately from bandwidth limits, and require `peakrate` and `minburst` together.
- Validate network downtime before disabling an interface and reject negative network and HTTP delays or jitter. Pressing Ctrl+C during a timed `network down` no longer interrupts the scheduled restoration.
- Kafka `fill` uses the configuration path resolved before writing messages. It preserves permissions, ownership and symlinks and rolls back the file if reloading fails. For new experiments, rollback and recovery stop if a symlink redirects the saved path.
- Redis key expiration preserves fractional seconds to millisecond precision. Zero still expires keys immediately.
- Redis `cache-limit` now rejects percentages missing the `%` suffix and still accepts values above 100% to raise the current limit.
- Check JVM, file and VM parameters before starting an experiment.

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

[Unreleased]: https://github.com/chaos-mesh/chaosd/compare/v1.6.0...HEAD
[1.6.0]: https://github.com/chaos-mesh/chaosd/compare/v1.5.0...v1.6.0
[1.5.0]: https://github.com/chaos-mesh/chaosd/compare/v1.4.1...v1.5.0
