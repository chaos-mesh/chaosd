# Changelog

All notable changes to Chaosd will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Changed

- Recover active network experiments before upgrading from v1.6.0. Earlier network rules do not record all the data required for replay. [#317](https://github.com/chaos-mesh/chaosd/pull/317)
- Omit `--uid` (CLI) or `uid` (HTTP API) to generate a UUID. An explicit UID must be a valid UUID and cannot belong to an active experiment. Existing experiments remain searchable and recoverable by their original IDs. [#310](https://github.com/chaos-mesh/chaosd/pull/310), [#312](https://github.com/chaos-mesh/chaosd/pull/312), [#315](https://github.com/chaos-mesh/chaosd/pull/315)
- Only omitted inputs receive defaults. Explicit zero is rejected for JVM ports, memory workers, file append counts, HTTP selector ports, and bandwidth peak settings. The HTTP API rejects `null` fields. Omit optional paths, schedules, durations, clock IDs, DNS fields, and network timing parameters instead of passing empty strings. [#315](https://github.com/chaos-mesh/chaosd/pull/315)
- Redis `cache-limit` and disk fill accept exactly one of size and percentage. Redis `cache-expiration` requires an explicit expiration. Use `--size 0` to remove the Redis memory limit or `--expiration 0` to expire keys immediately. [#309](https://github.com/chaos-mesh/chaosd/pull/309), [#315](https://github.com/chaos-mesh/chaosd/pull/315)
- Process attacks require a positive signal. Clock attacks require a positive PID. The CLI rejects extra positional arguments (including a separate boolean value such as `--fallocate false`; use `--fallocate=false`) and rejects combining a `search` UID with list or filter flags. [#315](https://github.com/chaos-mesh/chaosd/pull/315)
- CPU stress now requires both `load` (1–100) and `workers` (nonzero) in the CLI and HTTP API. To retain the previous CLI defaults, pass `--load 10 --workers 1`. [#308](https://github.com/chaos-mesh/chaosd/pull/308)
- JVM `mysql` now requires an explicit `mysql-connector-version` (`5` or `8`) in both the CLI and HTTP API. Redis Sentinel `stop` and `restart` default `flushConfig` to `true` in the HTTP API to match the CLI. [#316](https://github.com/chaos-mesh/chaosd/pull/316)
- Memory stress requires a fixed total `size` such as `100MiB`. Replace percentages with a byte size and move `options` to the dedicated `size`, `workers` and `time` fields. The bundled memStress v0.4.0 starts workers together and handles ramp times below 1 ms. [#317](https://github.com/chaos-mesh/chaosd/pull/317)
- Disk sizes must be positive and fit in a signed 64-bit byte count. [#309](https://github.com/chaos-mesh/chaosd/pull/309)
- Use Go durations such as `500ms` or `1m30s` for network `down` and `flood`, HTTP delays, and JVM latency. Immediate `down` and `flood` also accept bare seconds, and JVM latency still accepts integer milliseconds. Scheduled attacks require a positive duration except for HTTP `request`. Disk reads and writes require a positive duration when supplied. [#309](https://github.com/chaos-mesh/chaosd/pull/309)
- HTTP `request` requires a positive `count` in the API. The CLI still defaults to one request. [#309](https://github.com/chaos-mesh/chaosd/pull/309)
- Kafka `io` requires a broker host and port, and Kafka `fill`/`io` require a readable configuration file. Redis Sentinel stop and restart require a readable and writable configuration file. File creation and deletion accept exactly one file or directory. [#309](https://github.com/chaos-mesh/chaosd/pull/309)

### Fixed

- Reject `NaN` in network percentages and correlations before applying traffic control rules. [#317](https://github.com/chaos-mesh/chaosd/pull/317)
- Redis Sentinel `stop` and `restart` now use the supplied password when saving the Sentinel configuration before shutdown. [#317](https://github.com/chaos-mesh/chaosd/pull/317)
- HTTP `request` disables connection reuse unless `enable-conn-pool` is enabled. [#315](https://github.com/chaos-mesh/chaosd/pull/315)
- Network `dns` maps only the requested hostname and preserves aliases, comments, file ownership, and permissions. Supply a hostname and IP address, a DNS server address, or both; only an explicit `dns-server` changes `/etc/resolv.conf` (the former default `123.123.123.123` is no longer applied automatically). Hosts-only and resolver-only DNS experiments can run together while conflicting DNS experiments are rejected. [#310](https://github.com/chaos-mesh/chaosd/pull/310)
- Starting or recovering network experiments preserves TCP exceptions, rule order, interfaces, and bandwidth units, and isolates IP sets by hashing the full experiment UID. Multi-interface filtered traffic control collisions are rejected with HTTP 400. Recover active network experiments before upgrading from v1.6.0. [#310](https://github.com/chaos-mesh/chaosd/pull/310)
- Persist recovery snapshots per scheduled experiment run so scheduled attacks recover using each run's captured state. [#288](https://github.com/chaos-mesh/chaosd/pull/288), [#306](https://github.com/chaos-mesh/chaosd/pull/306)
- Treat an already exited `PortOccupyTool` process as recovered during port-occupied network recovery. [#292](https://github.com/chaos-mesh/chaosd/pull/292)
- Keep CLI defaults isolated per subcommand. Kafka `fill` defaults to 4096-byte messages and accepts `--config`; network `down` requires its own duration and `delay` no longer inherits the partition direction. [#309](https://github.com/chaos-mesh/chaosd/pull/309)
- Default network `flood` to one parallel stream in the API, require `peakrate` and `minburst` together for bandwidth limits, validate `network down` duration before disabling the interface, and isolate timed `network down` restoration from Ctrl+C interrupts. [#309](https://github.com/chaos-mesh/chaosd/pull/309)
- Kafka `fill` preserves configuration file mode on write and rolls back the file if the reload command fails. [#309](https://github.com/chaos-mesh/chaosd/pull/309)
- Redis key expiration preserves fractional seconds to millisecond precision via `PEXPIRE`, and `cache-limit` requires the `%` suffix while allowing values above 100%. [#309](https://github.com/chaos-mesh/chaosd/pull/309)
- Validate JVM, file, and VM parameters before dispatching experiments. [#309](https://github.com/chaos-mesh/chaosd/pull/309)
- Enforce each HTTP attack route's canonical experiment `kind` regardless of any `kind` field in the request body, validate IP filters for `network bandwidth`, and fix the Swagger request body type for user-defined attacks. [#316](https://github.com/chaos-mesh/chaosd/pull/316)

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
