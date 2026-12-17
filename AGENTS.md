# Notes for contributors and coding agents

## Documentation

The [`docs/`](docs/index.md) folder is the documentation site (Zensical, see `zensical.toml`), published to GitHub
Pages by `.github/workflows/docs.yml`: `dev` for master, a version per release. Its sections are folders, as in the
navigation:

| Folder | Holds |
|---|---|
| `index.md`, `how-it-works.md` | What fan2go is, one example, and what it does with a fan from detection to control |
| `getting-started/` | Install, first steps |
| `configuration/` | Every option: what it does, its default, an example (an overview, `fans.md`, `sensors.md`, `curves.md`) |
| `guides/` | One goal from start to end (running fan2go and its systemd unit, external commands, FAQ) |
| `reference/` | Commands and exit codes, the API, metrics, known hardware quirks |
| `development/` | The design documents: how the core systems work and why, decisions, alternatives, known limitations |

- A new page goes into the folder of its kind and into `nav` of `zensical.toml`.
- When a change affects one of these systems, update the matching pages in the same pull request. This includes new
  or changed behaviour, defaults, config keys, fixed limitations and new known limitations.
- `make docs` builds the site and must pass: a broken link or anchor fails. `make docs-serve` previews it on
  http://localhost:8001. Links between pages are relative (`../configuration/fans.md#advanced-options`, anchors as
  the site makes them); links to files outside `docs/` are absolute GitHub URLs.
- The README and messages of the binary link to the site without a version
  (`https://markusressel.github.io/fan2go/guides/service/`). `pages/404.html` forwards such a link to the version
  the root shows (`latest`, or `dev` before the first release), so the page must keep its path.
- The site colors fans, sensors and curves (the words and their keys in `code`) by `docs/javascripts/entities.js`,
  with the colors of `docs/stylesheets/extra.css`. Write them as these words: "a fan", "the curve of a fan", not "a
  cooler" or "a profile". The RPM sensor and the measured RPM curve of a fan stay uncolored ("RPM sensor", "fan
  curve").
- `docs/javascripts/terms.js` links the first mention of a term on each page to the section that explains it, like
  Wikipedia. A new config key or concept with a section of its own gets an entry; `make docs` checks the targets
  (`scripts/check-terms.py`). Write the term the same way everywhere, so it is found: `minPwm` in `code`, "fan
  analysis" in the text.
- Notes use the site's admonitions (`!!! note`, `!!! warning "Title"`), not GitHub's `> [!NOTE]`. The README is for
  GitHub and keeps `> [!NOTE]`.
- Before a release, check the documents against the code and fix any drift (see [RELEASING.md](RELEASING.md)).

## Writing docs

The user pages (all but `development/`) are for someone who meets fan2go for the first time. On a page:

- Full sentences with their verbs. A list of several things is a bulleted list.
- Explain a term with things the reader knows, the first time it appears, then an example. Never explain a term with
  two other new terms.
- Show before you tell: a concept gets a short example of the configuration, and the text says which parts of the
  example are which ("`cpu` is a fan, `cpu_curve` a curve").
- Concrete beats general when it is as short: "the BIOS", not "an external controller".
- One word for one thing. A value fan2go writes is a "PWM value" (0..255); a value of a curve is a "curve value";
  the glossary in `development/interfaces.md` has the others. Config keys stay as they are.
- Each detail has one home, by section, and the others link to it:
    - Home, How it works and Getting started: what it is, why, and one example. No defaults, timings or edge cases.
    - Configuration: every option, what it does, its default, an example.
    - Guides: one goal from start to end; options only as far as the goal needs them.
    - Reference: everything else for users: every command and its output, the API, metrics, edge cases.
    - Development: why it works that way.
- Check a page with a cold read: `make cold-read PAGE=docs/<page>.md` runs a reader that knows only the front page,
  How it works and that page, and reports what it understood, what it had to guess, the sentences it stumbled over
  (with a severity) and contradictions. A page is done when the reader explains it back right and reports no
  severity 2 or 3. A cold reader can't see a vague word or a detail on the wrong level: that takes a review by
  someone who knows the code.
- Check the docs as a whole with blind research: `scripts/doc-research.py scripts/doc-questions.json <out>/` gives
  each user question in `scripts/doc-questions.json` (with its answer, checked in the code) to a reader that only has
  the user pages, their navigation and their links. Its report has the answer, the pages it read and their words,
  and what contradicts or repeats between pages. Grade the answers against the file. Longer is not better: a change
  keeps every answer right and doesn't make a reader read more words for it. A new feature gets a question.

## Known hardware quirks

Device-specific behaviour goes into the registry in `internal/quirks/registry.go`, never into heuristics. See
[docs/reference/hardware-quirks.md](docs/reference/hardware-quirks.md#adding-an-entry):

- Identify the device exactly (hwmon `name`, optionally a modalias glob).
- Back every behaviour of an entry with a primary source: a kernel doc or driver source link, pinned to a commit,
  first in `Sources`. Behaviour that is only known from a user report is documented as a config recipe instead.
- Increment the entry's `Version` on every change of its readback formula. The daemon doesn't analyze the affected
  fans again on its own (the analysis stops them): it keeps their data and logs a warning on every start that
  recommends `fan init` (see [Persistence](docs/reference/hardware-quirks.md#persistence)). Say so in the changelog
  entry (under `### Changed`: it isn't a breaking change).
- Add a fake sysfs tree under `internal/hwmon/testdata/sysfs/`, tests for formulas and advice, and a row in the docs.

## Pull requests

Fill in every section of the [pull request template](.github/pull_request_template.md). A pull request with a change
users can notice adds its entry to [CHANGELOG.md](CHANGELOG.md) (see below); the text of a release is made from it.

Set every label that applies to the pull request, often more than one: `bug` for a fix, `enhancement` for a feature,
`documentation` for changes to the docs, and `breaking-change` for a breaking change (an entry under
`### Upgrade notes`, see [RELEASING.md](RELEASING.md#during-development-recording-breaking-changes)).

## Writing the changelog

`CHANGELOG.md` follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/); its section of a version is the text
of the GitHub release (releasekit adds icons, absolute links and the list of pull requests). Write it for someone who
runs fan2go and decides whether to update:

- Add the entries of a pull request under `## [Unreleased]`, under the heading of their kind. The headings are
  `### Upgrade notes`, `### Added`, `### Changed`, `### Deprecated`, `### Removed`, `### Fixed`, `### Security`, in that
  order, each at most once per version.
- `### Upgrade notes` is for breaking changes only (see [RELEASING.md](RELEASING.md)): what changes, who is affected
  and what they have to do, complete. The release then proposes the next major version. A change users should know
  about that isn't breaking (a new database format version, a quirk that recommends `fan init`) is an entry under
  `### Changed` or `### Fixed` that says so.
- Each entry starts with a bold lead-in, a short noun phrase in sentence case with a period inside the bold, then one
  to three sentences: what changes for the user, with the config key or command in backticks. At most about four
  lines of 120 characters.
- Details have their home in the docs: link the page (relative, `docs/configuration/fans.md#advanced-options`) instead
  of repeating defaults or edge cases. The release links it to the docs of its version.
- The pull request at the end, as a reference link: `([#647])`, several as `([#12], [#15])`. The number exists only
  once the pull request does: add it in a commit right after `gh pr create`. The release adds the link.
- The rules of "Writing docs" apply: full sentences, the same words ("a fan", "the curve of a fan", "PWM value").
- An image is optional, for a change users see (e.g. the output of a new command): `![alt text](docs/assets/releases/1.1.0-fan-status.webp)`
  on its own line, indented like the entry. Keep it small (WebP or PNG, under about 300 KB): it stays in the git history.

Example:

```markdown
### Fixed

- **it87 fans with a board id in their name.** The quirks of the it87 driver now also apply when its hwmon `name` has
  the suffix of a Gigabyte board, e.g. `it8689_00000000`. See [Known hardware quirks](docs/reference/hardware-quirks.md). ([#647])
```
