# Work on Chaosd

Chaosd injects faults on Linux hosts. Its Cobra CLI and Gin HTTP service share the attack service and SQLite stores.

## Change fault behavior

- Trace the affected fault through CLI construction in `cmd`, validation and defaults in `pkg/core`, HTTP binding in `pkg/server/httpserver`, both dispatch paths in `pkg/server/chaosd`, persistence, and recovery. Update affected paths as needed, including the kind mapping in `pkg/core/experiment.go`. Check route registration in `pkg/server/httpserver/server.go` when changing HTTP availability.
- Keep serialized recovery fields compatible with existing experiments. Preserve values captured during execution, such as PIDs and original permissions, through the final store update. Keep disk CLI and service configurations distinct.
- The host wiring in `pkg/server/server.go` and `cmd/server/module.go` uses `pkg/crclient.NodeCRClient` with the Chaosd process PID. `pkg/container` is outside the active wiring. Preserve its exported interfaces and the public gRPC helpers in `pkg/utils` unless the task explicitly changes their APIs.
- Look in `pkg/scheduler` for in-memory scheduling and `pkg/store` for persisted experiment data. The `Makefile`, `Dockerfile`, `hack`, `.github/workflows`, and `tools` cover builds, packaging, and CI.

## Validate safely

- Choose the Go toolchain using `go.mod` and `.github/workflows/ci.yml`. SQLite requires cgo and a C compiler. See [build and check targets](README.md#contributing).
- Use input-validation tests or mocks for routine checks. Keep real fault injection off workstations during routine validation. Run `make unit-test` and `make integration-test` only on disposable Linux. Use a fresh experiment UID unless testing duplicates.
- Use small fixtures and representative tests for critical behavior, regressions, and boundaries. Assert observable outcomes, keep checks that catch key failures when simplifying tests, and avoid duplicating coverage of shared validation or unchanged paths. Favor useful coverage over counts or percentages.
- Use help and version for smoke checks without experiment state. Search and server startup can create `chaosd.dat`.
- `make check` formats files in place. Inspect the diff afterward because CI rejects formatting drift. Use `make fmt` to format. The tidy check reports drift without rewriting files. Apply module changes with `go mod tidy`.
- A cross-build verifies the binary build. Verify fault execution and the target helper bundle separately when needed. Clock injection is unsupported on arm64. Report which checks ran, whether static checks, builds, selected tests, or actual fault execution.
- For Swagger changes, update handler annotations and `pkg/core` types. Regenerate the Swagger files with `SWAGGER=1 make chaosd` and leave generated files to that command. Review its output and verify the `swagger_server` build separately from the default build. Keep `docs/placeholder.go` for builds without generated documentation.

## Preserve operational state

- Chaosd locates `chaosd.dat` and adjacent helpers relative to the executable. Preserve the database, serialized recovery configuration, and fault-created backups during maintenance, checks, and cleanup. Keep `tools` beside deployed executables or verify the configured external helper paths.
- Cron jobs, recovery timers, and disk process pools live in memory and do not resume from SQLite after restart. Cancel future runs through the owning service. CLI recovery cannot cancel another process's schedules, and the current run still relies on its recovery timer. Consult [fault-specific recovery limits](README.md#preserve-experiment-state) before describing what recovery can do.

## Manage dependencies and caches

- Treat the Chaos Mesh main and API modules, their daemon interfaces, and packaged helpers as a compatibility set. Before changing dependencies or root `go.mod` replacements, check effective versions and the upstream requirement behind each replacement. `tools/file` shares the root module and is covered by `go test ./...`.
- Before installing or building, check project cache conventions and `go env GOCACHE GOMODCACHE GOPATH`. Reuse project or default shared caches across tasks, checkouts, and agents. Isolate source, test output, and runtime state. Pass selected cache paths to delegated work and rerun tests with `go test -count=1`.
- If a cache is unwritable, find a writable shared cache or request permission for the required directory. Use a temporary cache only if shared caches are unavailable or corrupted, or for explicit cold-cache validation. Record the reason, path, and cleanup plan.
- Reuse BuildKit cache mounts or fixed volumes with IDs suited to the platform and toolchain. Reuse matching `bin/tools` outputs and versioned downloads from the helper cache. `hack/dependency-versions.sh` pins helper versions. `hack/install-tools.sh` maps architectures and installs helpers using `CHAOSD_TOOLS_CACHE` when set.
- Clean up only this task's unused temporary outputs, exception caches, containers, and mounts. Preserve shared caches, source, and recovery backups. Never run global Docker prune as part of cleanup.

## Prepare changes for delivery

- Sign off commits with `git commit -s`.
- Keep changelog entries under `Unreleased` using Keep a Changelog categories until a release is selected. Describe major capabilities, significant fixes, and necessary upgrade or compatibility notes by their user-visible result. Group dependency upgrades. Omit routine documentation, CI, cache, fixture, and internal changes unless they materially affect users. End each entry for merged PRs with links to those PRs.
