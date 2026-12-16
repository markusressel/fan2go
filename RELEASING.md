# Releasing fan2go

fan2go follows [semantic versioning](https://semver.org/):

- **major** (`1.4.2` → `2.0.0`): breaking changes,
- **minor** (`1.4.2` → `1.5.0`): new features, without breaking changes,
- **patch** (`1.4.2` → `1.4.3`): bug fixes only.

Releases up to `0.16.0` used the pre-1.0 convention (breaking changes bumped the minor version). The first release with
breaking changes after `0.16.0` is `1.0.0`; from then on, the rules above apply strictly.

## During development: recording breaking changes

Every pull request has a **"Breaking changes / upgrade notes"** section (see
[the PR template](.github/pull_request_template.md)). The public interface is:

- config keys, their documented semantics and their defaults,
- the config file search paths and the environment variables with the `FAN2GO_` prefix,
- exit codes, signals (e.g. `SIGHUP` reloads the config),
- CLI commands, subcommands and flags (not their output, see below),
- metric names, labels, types and their documented meaning,
- the push API, the contract for applications: the Go package `pkg/api/v1` (its types and the client) and the event
  stream `GET /stream` (its event types, their fields and parameters),
- the REST API endpoints, their status codes and the few fields documented in [docs/reference/api.md](docs/reference/api.md) (everything else in the
  REST bodies is best effort and can change in any release),
- the database format: a new version reads the database of an older one (see "Database format and downgrades" below).

A change is breaking if it changes any of these incompatibly, so that an existing user may notice it after upgrading
without changing anything. A change of the control behaviour that can make a fan run slower or stop where it didn't
before is breaking as well, even as a bug fix, and even if it is only a change of timing or tuning.

Not covered: the output of the CLI (it is written for humans; machine-readable output is planned as an explicit
option, see [#417](https://github.com/markusressel/fan2go/issues/417)), log lines, warning texts, and the exact timing
and tuning of the control behaviour within its documented semantics (e.g. detection delays, kick values, analysis
heuristics), unless the change can make a fan run slower or stop (see above). Changing them is a bug fix or a
feature, not labeled `breaking-change`; describe it in the PR's upgrade notes if users may notice it, so it reaches
the release notes. See [docs/development/daemon.md](docs/development/conventions.md#versioning-and-upgrade-notes) for the reasons.

For a breaking change:

1. describe it in the PR's "Breaking changes / upgrade notes" section, written for users: what changes, who is
   affected, what they have to do, and
2. add the `breaking-change` label to the PR.

[Release Drafter](.github/release-drafter.yml) collects merged PRs into a draft release, lists PRs labeled
`breaking-change` in a "⚠️ Breaking changes" section and proposes the next version from the labels (see
[the version resolver](.github/release-drafter.yml)).

## Database format and downgrades

The database stores its format version (`persistence.FormatVersion`, in the `meta` bucket; a database without it has
version 1). Increment it in a change that makes an older fan2go misread the stored data, delete it as corrupt or use it
with a different meaning, e.g. a new encoding of an existing entry. New fields and new buckets that an older version
ignores don't need a new version. A new version must read databases of all older format versions (migrating them if
needed), so an upgrade never makes the fans be analyzed again.

Downgrades are supported between releases with the same format version. An older release that finds a database with
a newer format version neither reads nor changes it: the daemon exits with code 78 before it touches a fan (systemd
doesn't restart it), other commands with code 1. The user can install the newer release again, or move the database
away to start with an empty one, which analyzes all fans again (this stops them for a moment). An increment of the
format version is therefore not a breaking change, but describe it in the PR's upgrade notes: it ends downgrades to
earlier releases. The check exists since 1.0.0; releases up to `0.16.0` ignore the version and may delete entries
they can't parse.

## Cutting a release

1. **Collect the upgrade notes.** List the merged PRs labeled `breaking-change` since the last release:

   ```shell
   gh pr list --state merged --label breaking-change --search "merged:>$(git log -1 --format=%cI $(git describe --tags --abbrev=0))" --json number,title,url
   ```

   Read their "Breaking changes / upgrade notes" sections.

2. **Add an upgrade warning for the Arch packages** if there are breaking changes. Append an entry for the new version
   at the end of the notes in [`packaging/aur/fan2go.install`](packaging/aur/fan2go.install):

   ```text
   == 1.0.0
   statistics.host now defaults to 127.0.0.1. Set `statistics.host: 0.0.0.0` to keep remote Prometheus scrapes working.
   onExit.speed is now mapped through the fan's pwmMap, like curve values.
   ```

   pacman shows these lines when a user upgrades across that version (both `fan2go` and `fan2go-git`). Keep each
   entry short and actionable; link to the release notes for details. Merge this change before publishing the release.

3. **Sync the docs with the code.** Check that the pages in [`docs/`](docs/index.md) still describe the code that is
   being released: options and defaults on the user pages, decisions and known limitations in the design documents.
   Fix any drift in a PR and merge it before publishing the release: the site keeps the docs of each release as they
   were at its tag.

4. **Update the Makefile default version** (`VERSION ?=` in the [`Makefile`](Makefile)) to the new version, so local
   builds from the tag report it. CI and the Arch packages pass the version explicitly, so release artifacts are
   correct either way. On an up-to-date `master` without local changes:

   ```shell
   releasekit release prepare 1.0.0
   ```

   It sets the version, shows the diff and commits and pushes it to `master` after you confirm (see
   [`releasekit.toml`](releasekit.toml)). `releasekit release publish` is turned off for fan2go: the tag comes from the
   next step.

5. **Publish the GitHub release; this creates the tag.** Open the draft release that Release Drafter keeps up to date
   (Releases page, or `gh release list`). Then:
   - fill the "Upgrade notes" section from step 1, or remove it if there are no breaking changes,
   - check the proposed version against the rules above and correct it if needed (e.g. if a PR was labeled wrong),
   - set the tag to the version (e.g. `1.0.0`), targeting `master`, with the same release title, and publish.

   Publishing creates the tag. Don't push the tag yourself: the Go workflow then finds no published release for it and
   fails. The tag push triggers:
   - the [Go workflow](.github/workflows/go.yml): builds the release with [GoReleaser](.goreleaser.yaml) (with the
     version from the tag) and attaches the assets to the published release (a few minutes later), keeping its title
     and notes. The assets are the binaries (`fan2go-linux-<arch>[-no-nvml]`), the `.deb` and `.rpm` packages, a source
     archive with vendored Go modules, `SHA256SUMS` and the attestation bundle `fan2go-<version>.sigstore.json`.
     Every asset gets a signed build provenance attestation (see "Verify a download" in [docs/getting-started/install.md](docs/getting-started/install.md#verify-a-download)).
     The workflow sets the release title to the tag and marks the release as a pre-release exactly if the tag has a
     pre-release suffix (e.g. `1.0.0-rc.1`), so edit neither in the draft. If no published release exists for the
     tag (e.g. the tag was pushed by hand), the workflow fails without uploading anything: publish the draft for the
     tag, then re-run the failed job. If the workflow fails later, re-run it soon: a re-run first deletes the
     release assets of the earlier run (binaries, packages, source archive, `SHA256SUMS`, attestation bundle; other
     assets stay), then uploads and attests rebuilt ones. Until it finishes, the release has no downloads, and a much
     later re-run may build with a newer Go version and give different checksums than files users already
     downloaded. Don't enable immutable releases for the repository: the assets
     are attached after publishing, which an immutable release doesn't allow.
   - the [AUR Packages workflow](.github/workflows/aur-packages.yml): test-builds the `fan2go` (from the tag's source
     tarball) and `fan2go-git` packages from [`packaging/aur`](packaging/aur). It doesn't publish anything.
   - the [Documentation workflow](.github/workflows/docs.yml): publishes the docs of the tag as their own version on
     https://markusressel.github.io/fan2go/. A release also becomes `latest`, which the root of the site shows; a
     pre-release (e.g. `1.0.0-rc.1`) gets its version without `latest`.

6. **Publish the AUR packages** once the AUR Packages workflow for the tag has passed. On an Arch Linux machine with
   your AUR SSH key and releasekit, the maintainer's release tool:

   ```shell
   releasekit aur publish 1.0.0
   ```

   It reads the packages from [`releasekit.toml`](releasekit.toml), updates your AUR clones (`fan2go` and `fan2go-git`
   in releasekit's AUR directory; missing clones are created), sets `pkgver` and the checksum of the stable package,
   test-builds both packages in a temporary directory, shows the diff and pushes after you confirm. Answering "no"
   restores the clones; so does an error, for the packages that were not pushed. The packaging files come from git, not
   from your checkout: those of the stable package from the release tag (so its dependencies match the code it builds),
   those of `fan2go-git` from `origin/master`. If `fan2go-git` is built from the same commit as the published package
   but a packaging file changed, its `pkgrel` is raised. A packaging-only fix of the same version is published with
   `releasekit aur publish 1.0.0 --ref origin/master --pkgrel 2`.

## AUR packages

The PKGBUILDs live in [`packaging/aur`](packaging/aur) and are the source of truth; don't edit them on the AUR
directly, the next release overwrites them.

- `fan2go`: built from the release tarball. Its `pkgver` and checksum are set by releasekit.
- `fan2go-git`: built from `master`. It contains unreleased changes, including breaking ones; its upgrade warnings
  only fire once the corresponding version has been tagged. Every install and upgrade of it prints a note that says so
  and points to `fan2go`.

Publishing is deliberately manual (`releasekit aur publish`): an AUR SSH key grants push access to every package of
the account, and a PKGBUILD runs code on users' machines, so the key is not stored in GitHub.

Pull requests that change `packaging/aur` and release tags build both packages in CI.
