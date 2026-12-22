# Changelog

All notable changes to Chaosd will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Changed

- Network `loss`, `corrupt` and `duplicate` require a percentage greater than 0 and at most 100. Correlation can still be 0. [#322](https://github.com/chaos-mesh/chaosd/pull/322)
- Optional attack strings can be empty and optional JSON fields can be `null`. Memory stress accepts an empty `options` array. [#322](https://github.com/chaos-mesh/chaosd/pull/322)
- Network `down` and `flood` require an explicit positive duration. Replace `-1` and `0` with a finite duration. Floods require at least `10ms` and a positive iperf rate. [#319](https://github.com/chaos-mesh/chaosd/pull/319)
- Network port filters accept values from 0 to 65535 and reject reversed ranges. [#319](https://github.com/chaos-mesh/chaosd/pull/319)
- Redis `cache-limit` validates sizes and rejects percentages that yield less than one byte. Use `--size 0` or `"cacheSize": "0"` to remove the limit. [#319](https://github.com/chaos-mesh/chaosd/pull/319)
- Trim surrounding whitespace in structured CLI and HTTP inputs. Keep numbers and units together in bandwidth and flood rates. [#321](https://github.com/chaos-mesh/chaosd/pull/321)

### Fixed

- Go clients preserve `fallocate: false` and `flushConfig: false` in HTTP requests. Redis Sentinel shutdown failures are now reported. [#322](https://github.com/chaos-mesh/chaosd/pull/322)
- JVM latency treats integer milliseconds as decimal even with leading zeros. New JVM experiments show their action in search results. [#322](https://github.com/chaos-mesh/chaosd/pull/322)
- UID searches accept explicit defaults such as `--limit=0` and `--asc=false`. [#322](https://github.com/chaos-mesh/chaosd/pull/322)
- **Network `down`:** Run timed network `down` asynchronously in both HTTP and CLI modes so HTTP requests return before the interface goes down (avoiding 5s client timeouts on single-NIC hosts and Chaos Mesh retry loops) and CLI `chaosd attack network down` returns immediately instead of blocking for the duration; persist the helper PID so early recovery stops the pending restoration cleanly without races or zombies, and validate interface names before running `ifconfig`. [#320](https://github.com/chaos-mesh/chaosd/pull/320)

## [1.7.0] - 2026-12-20

### Changed

- **Upgrade note:** Recover active network experiments before upgrading from v1.6.0, as earlier network rules do not store all fields needed for replay. [#310](https://github.com/chaos-mesh/chaosd/pull/310), [#317](https://github.com/chaos-mesh/chaosd/pull/317)
- **Strict defaults & CLI/HTTP input parsing:** Only omitted parameters receive defaults; explicit `0`, empty optional strings, and JSON `null` are rejected. The CLI rejects extra positional arguments (use `--flag=false` for booleans) and combining a `search` UID with list/filter flags. [#315](https://github.com/chaos-mesh/chaosd/pull/315), [#316](https://github.com/chaos-mesh/chaosd/pull/316)
- **Experiment UIDs:** Omit `--uid`/`uid` to auto-generate a UUID. Supplied UIDs must be valid UUIDs and cannot reuse an active experiment; existing experiments remain searchable and recoverable by their original IDs. [#310](https://github.com/chaos-mesh/chaosd/pull/310), [#312](https://github.com/chaos-mesh/chaosd/pull/312), [#315](https://github.com/chaos-mesh/chaosd/pull/315)
- **Stress attacks:** CPU stress requires explicit `load` (1–100) and `workers` (nonzero) in both CLI and HTTP API. Memory stress drops percentages and `options` in favor of a fixed total byte `size` plus dedicated `workers` and `time` fields (bundled with `memStress` v0.4.0). [#308](https://github.com/chaos-mesh/chaosd/pull/308), [#317](https://github.com/chaos-mesh/chaosd/pull/317)
- **Durations & per-fault validation:** Use Go durations (e.g. `500ms`, `1m30s`) across network `down`/`flood`, HTTP delay, JVM latency, disk I/O, and scheduled attacks (positive duration required for scheduled runs except HTTP `request`). Tightened required/exclusive inputs for `process` (positive signal), `clock` (positive PID), `disk fill` & `redis cache-limit` (size or `%` exclusively), `redis cache-expiration` (explicit expiration), `redis sentinel` (`flushConfig` defaults to `true` in HTTP API), `jvm mysql` (explicit `mysql-connector-version` `5`/`8`), `http request` (positive `count` in API), `kafka` (broker + readable config), and `file create`/`delete` (single target). [#309](https://github.com/chaos-mesh/chaosd/pull/309), [#315](https://github.com/chaos-mesh/chaosd/pull/315), [#316](https://github.com/chaos-mesh/chaosd/pull/316)

### Fixed

- **Network & DNS isolation:** `network dns` edits only the requested hostname while preserving aliases, comments, and file permissions, and no longer changes `/etc/resolv.conf` to `123.123.123.123` unless `dns-server` is set; non-conflicting hosts/resolver experiments can coexist. Network rules now hash full UIDs for ipsets, replay active rules in order (preserving TCP exceptions, interfaces, and bandwidth units), reject multi-interface filtered TC conflicts and `NaN` percentages/correlations, and validate bandwidth IP filters. [#310](https://github.com/chaos-mesh/chaosd/pull/310), [#316](https://github.com/chaos-mesh/chaosd/pull/316), [#317](https://github.com/chaos-mesh/chaosd/pull/317)
- **Scheduled runs & recovery reliability:** Persist independent recovery snapshots per scheduled run so concurrent or repeated runs recover with their own captured state. Treat exited `PortOccupyTool` processes as recovered, validate `network down` duration before disabling interfaces, and isolate timed `network down` recovery from Ctrl+C. [#288](https://github.com/chaos-mesh/chaosd/pull/288), [#292](https://github.com/chaos-mesh/chaosd/pull/292), [#306](https://github.com/chaos-mesh/chaosd/pull/306), [#309](https://github.com/chaos-mesh/chaosd/pull/309)
- **CLI & HTTP consistency:** Isolate CLI flag defaults per subcommand (fixing cross-subcommand bleed in `kafka` and `network`), lock each HTTP attack route to its canonical experiment `kind`, default `network flood` to 1 parallel stream in the API, require `peakrate`/`minburst` together, and fix the Swagger request type for user-defined attacks. [#309](https://github.com/chaos-mesh/chaosd/pull/309), [#316](https://github.com/chaos-mesh/chaosd/pull/316)
- **Service faults (HTTP, Redis, Kafka):** Disable HTTP `request` connection reuse unless `enable-conn-pool` is enabled; pass the configured password when saving Redis Sentinel config and preserve fractional Redis expirations via `PEXPIRE`; preserve file mode and roll back config on reload failure in `kafka fill`. [#309](https://github.com/chaos-mesh/chaosd/pull/309), [#315](https://github.com/chaos-mesh/chaosd/pull/315), [#317](https://github.com/chaos-mesh/chaosd/pull/317)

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

[Unreleased]: https://github.com/chaos-mesh/chaosd/compare/v1.7.0...HEAD
[1.7.0]: https://github.com/chaos-mesh/chaosd/compare/v1.6.0...v1.7.0
[1.6.0]: https://github.com/chaos-mesh/chaosd/compare/v1.5.0...v1.6.0
[1.5.0]: https://github.com/chaos-mesh/chaosd/compare/v1.4.1...v1.5.0
