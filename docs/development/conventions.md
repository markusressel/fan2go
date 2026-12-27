# Contributor rules: concurrency, time, builds and versioning

This document collects the rules that apply to every part of fan2go: how shared state is locked, how code waits and
measures time, which build variants exist, and what counts as a breaking change. Read it before a change that adds a
goroutine, a wait or a timeout, a cgo dependency, or anything users can see. The [daemon](daemon.md) document defines
the terms used here: control cycle, generation, registry, curve evaluator.

## Design decisions

### Concurrency: leaf locks, one writer per fan, `-race` in CI

**Decision:** Shared state is protected at the object that owns it:

- Each fan has a `sync.RWMutex` around its mutable fields. It is a leaf lock: no I/O and no other fan method runs
  under it (#544).
- Each curve stores its result under its own lock; only the curve evaluator evaluates curves (#553).
- The fan controller's statistics are guarded by a mutex; `GetStatistics` returns a copy.
- The REST API serializes fans, sensors and curves through `MarshalJSON` methods that take a snapshot under the lock.
- Per fan, the update loop is the only goroutine that writes to the fan.
- `configuration.CurrentConfig` is a plain global. Workers read it without a lock. It is only replaced during a
  reload, while all workers of the generation are stopped.

`make test` runs `go test -race -tags disable_nvml ./...`, and CI runs `make test`, so every pull request is checked
for data races.

**Why:** The RPM monitor, the update loop, the statistics and the API used to access the same fans without
synchronization (#544). Shared curves were evaluated by every fan that used them, concurrently (#553).

**Who benefits:** Maintainers: the race detector catches regressions. Users: no torn values in the API or metrics.

**Trade-offs:** The `CurrentConfig` invariant ("only written while everything is stopped") is a convention, not
enforced by the type system. Passing the config into the components is not done yet (out of scope of #542). NVML code
is excluded from the race-checked test run (`disable_nvml`).

### Time is injected

**Decision:** Code that waits or measures time uses `util.Clock` (`Now`, `After`, `NewTicker`). Production uses
`util.RealClock`; tests use `util.FakeClock`, which only moves on `Advance`. The fan controller, the sensor monitor,
the curve evaluator and the fan analysis take a clock; the control loops get the controller's time (`now`) on every
`Cycle`. All waits in the controller are context-aware (`sleepWithContext`), so a shutdown during a startup delay
or a PWM sweep returns right away (#542). User-facing delays are config keys: `fanResponseDelay`,
`fanController.pwmSetDelay` (global and per fan), the `analysis.*` delays and the `timeout` of `cmd` fans and sensors.

**Why:** Time-based behaviour (warm-up, stall detection, staleness, PWM write failure timeouts) was tested with real
sleeps or not at all. Hard-coded timeouts didn't fit slow `cmd` scripts.

**Who benefits:** Maintainers: deterministic, fast tests. Users with slow fans or scripts: tunable delays.

**Trade-offs:** The startup delays (2 s warm-up, 1 s update delay) and the PWM write failure timeout (10 s) are
constants. Not every component takes a clock yet (e.g. the evaluator restart delay). The notification worker can't
use `util.Clock` (`util` imports `ui`); its wait is a replaceable function (`workerWait`) instead.

### Build variants: `disable_nvml`

**Decision:** NVIDIA support (NVML via cgo) is behind the build tag `disable_nvml`: with the tag, stub files replace
the NVIDIA fans, sensors and the NVML handle. CI builds both variants for every architecture with GoReleaser
(`.goreleaser.yaml`; locally `make build` and `make build-no-nvml`), release binaries with the suffix `-no-nvml` are
the `disable_nvml` variant. The `.deb` and `.rpm` packages ship the NVML variant. The test suite runs with
`disable_nvml`.

All release binaries are built on Ubuntu 26.04. They don't link libsensors: fan2go loads `libsensors.so.5`,
`libsensors.so.4` (Fedora, RHEL, openSUSE) or `libsensors.so` at runtime and detects the hwmon chips in sysfs if none
is installed (see [sensors](sensors.md#libsensors-is-loaded-at-runtime-with-a-sysfs-fallback)). So the plain
binaries, the `.deb` and the `.rpm` packages contain the same binary, and the packages only recommend libsensors. CI
rejects binaries that need a glibc newer than 2.34 or have a `NEEDED` entry for libsensors, and runs `fan2go detect`
with libsensors on every architecture.

The NVML variant doesn't link `libnvidia-ml`: go-nvml leaves the NVML symbols unresolved at link time and loads
`libnvidia-ml.so.1` with `dlopen()` when fan2go initializes NVML. The binary is linked with lazy binding
(`-z lazy`), so it starts on machines without the NVIDIA driver; NVML initialization then fails and fan2go runs
without NVIDIA devices. CI checks that the NVML variant has the NVML symbols and the `disable_nvml` variant has none.

**Why:** NVML needs cgo at build time and the NVIDIA driver at runtime; some users don't want NVIDIA code in the
binary at all.

**Trade-offs:** NVIDIA code is not covered by `make test`. A config with `nvidia` fans or sensors fails validation in a
`disable_nvml` build ("This version of fan2go was built without NVIDIA (nvml) support"). The NVML variant doesn't
start with `LD_BIND_NOW=1` set, since the dynamic linker then has to resolve the NVML symbols at startup.

### Versioning and upgrade notes

**Decision:** fan2go follows semantic versioning, strictly from `1.0.0` on (`RELEASING.md`). Releases up to `0.16.0`
used the pre-1.0 convention. The public interface is:

- config keys, their documented semantics and their defaults,
- the config file search paths and the environment variables with the `FAN2GO_` prefix,
- exit codes, signals (e.g. `SIGHUP` reloads the config),
- CLI commands, subcommands and flags (not their output, see below),
- metric names, labels, types and their documented meaning,
- the push API, the contract for applications: the Go package `pkg/api/v1` (its types and the client) and the event
  stream `GET /stream` (its event types, their fields and the `interval` and `history` parameters). Its values of open
  sets (warning kinds and codes, controller states) can grow in any release. The package stays in the main module:
  its import path follows fan2go's major version (`.../fan2go/v2/pkg/api/v1` from 2.0.0 on), so a major release
  changes it even if the types don't change. A separate module would avoid that, at the cost of tagging and releasing
  two modules,
- the REST API endpoints, their status codes and the fields documented in [API](../reference/api.md). The REST API is
  legacy from 1.0.0 on: it stays, but everything else in its bodies is best effort (it follows the internal
  structures),
- the database format: a new version reads the database of an older one. An older version refuses to use the
  database of a newer one with a higher format version, without changing it (see
  [the database format version](persistence.md#database-format-version-refuse-a-newer-one)).

A change is breaking if it changes any of these incompatibly, so that an existing user may notice it after upgrading
without changing anything. A change of the control behaviour that can make a fan run slower or stop where it didn't
before is breaking as well, even as a bug fix, and even if it is only a change of timing or tuning.

Not covered: the output of the CLI (it is written for humans; machine-readable output is planned as an explicit
option, see [#417](https://github.com/markusressel/fan2go/issues/417)), log lines, warning texts, and the exact timing
and tuning of the control behaviour within its documented semantics (e.g. detection delays, kick values, analysis
heuristics), unless the change can make a fan run slower or stop (see above). Changing them is a bug fix or a
feature, not labeled `breaking-change`; its changelog entry says so if users may notice it, so it reaches the release
notes.

Every PR with a change users can notice adds its entry to `CHANGELOG.md`, whose section of a version is the text of the
release. A breaking PR gets the `breaking-change` label and an entry under `### Upgrade notes`, which makes releasekit
propose the next major version. For each release with breaking changes,
an entry is appended to `packaging/aur/fan2go.install`; pacman prints it when a user upgrades across that version, for
both `fan2go` and `fan2go-git`. AUR packages are published manually with releasekit (see `RELEASING.md`).

**Why:** fan2go controls hardware; a silently changed default (e.g. `statistics.host`, exit codes, stricter
validation) can break monitoring or stop the daemon after an unattended upgrade. A narrower contract would leave users
without warning; a wider one, covering every line of output and every timing, would make nearly every control fix a
major release, until the major versions say nothing.

**Why the push API and not REST:** the REST bodies are the internal structures of fans, sensors and curves (with
golden-file tests, but every refactoring touches them), while `pkg/api/v1` has its own types with a documented
`null` rule and PWM domains, a Go client, and costs the daemon one encoding per control cycle instead of one per poll
(see [Interfaces](interfaces.md#push-api-an-event-stream-encoded-once-per-cycle)). Covering every REST field as well
would freeze the internals.

**Who benefits:** Users of the Arch packages, packagers and anyone reading release notes.

**Trade-offs:** Upgrade notes are a manual step at release time. `fan2go-git` users get the warnings only once the
version is tagged, after they already run the change. `releasekit release prepare` sets the Makefile's `VERSION` default.
