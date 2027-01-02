# Qualflare CLI

[![CI](https://github.com/qualflare/qualflare-cli/actions/workflows/ci.yml/badge.svg)](https://github.com/qualflare/qualflare-cli/actions/workflows/ci.yml)
[![Quality Gate](https://sonarcloud.io/api/project_badges/measure?project=Qualflare_qualflare-cli&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=Qualflare_qualflare-cli)
[![Coverage](https://sonarcloud.io/api/project_badges/measure?project=Qualflare_qualflare-cli&metric=coverage)](https://sonarcloud.io/component_measures?id=Qualflare_qualflare-cli&metric=coverage)
[![Release](https://img.shields.io/github/v/release/qualflare/qualflare-cli)](https://github.com/qualflare/qualflare-cli/releases/latest)
[![npm](https://img.shields.io/npm/v/@qualflare/cli?logo=npm)](https://www.npmjs.com/package/@qualflare/cli)
[![Docker](https://img.shields.io/docker/v/qualflare/qf?logo=docker&label=docker&sort=semver)](https://hub.docker.com/r/qualflare/qf)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)
[![Phare badge](https://img.shields.io/endpoint?url=https%3A%2F%2Fstatus.qualflare.com%2Fshield-badges%2Fstatus.json&style=flat)](https://status.qualflare.com)
[![Phare badge](https://img.shields.io/endpoint?url=https%3A%2F%2Fstatus.qualflare.com%2Fshield-badges%2Favailability.json&style=flat)](https://status.qualflare.com)

Upload test results to [Qualflare](https://qualflare.com) from any CI pipeline or local machine. Supports 27 testing frameworks with automatic format detection.

## Installation

**Homebrew** (macOS / Linux — recommended)

```bash
brew install qualflare/tap/qf

# Upgrade to the latest version
brew upgrade qualflare/tap/qf
```

**npm** (any OS, Node ≥ 16) — downloads the platform-native binary and puts `qf` on your `PATH`:

```bash
npm install -g @qualflare/cli
```

**Docker** — run without installing anything, ideal for CI. Multi-arch (amd64 + arm64), published to both GitHub Container Registry and Docker Hub:

```bash
# GitHub Container Registry (no login needed to pull)
docker run --rm ghcr.io/qualflare/qf version

# Also on Docker Hub — pin a version for reproducible CI
docker run --rm docker.io/qualflare/qf:0.11.0 version
```

To collect results from a pipeline, mount your workspace and pass your token — see [CI/CD](#cicd) for the full flow.

**Binary download** — grab the latest release for your platform from the [Releases](https://github.com/qualflare/qualflare-cli/releases/latest) page and place `qf` on your `PATH`.

**Build from source** — requires Go 1.25+: `git clone` then `make build`. The binary lands in `build/qf`.

## Getting Started

**1. Sign in**

Pick a short local identifier (the project slug shown in the dashboard works well):

```bash
qf login myapp
```

This opens your browser to sign in. On a remote or SSH machine, add `--no-browser`: `qf` prints a link to open on any device, then asks for the code shown there.

```bash
qf login myapp --no-browser
```

Credentials, including the refresh token, are written to `qualflare/config.toml` in your user configuration directory (`0600`; see [Configuration](#configuration) for the path on each OS) and renewed automatically. Run `qf login --help` for options.

**Using an API token instead**

Create a token under **Project → Settings → Access Tokens** in the [Qualflare dashboard](https://app.qualflare.com) (`/project/<slug>/settings/access-tokens/`), then run `qf login myapp --with-token` and paste it at the hidden prompt.

**2. Upload your first report**

```bash
qf myapp collect path/to/results.xml
```

The framework is detected automatically from the filename and file content. You're done.

## Usage

### Collect test results

```bash
# Auto-detect framework from filename / content
qf myapp collect results.xml

# Multiple files (glob or space-separated)
qf myapp collect test-results/*.xml

# Specify the framework explicitly
qf myapp collect report.json --format playwright

# Parse and preview locally without sending (no auth required)
qf myapp collect results.xml --dry-run --output json

# Upload, then print one JSON line on stdout:
# {"launch":12,"url":"https://app.qualflare.com/project/…","total":48,"passed":46,"failed":2,"skipped":0,"errors":0}
qf myapp collect results.xml --output json

# Upload videos and Playwright traces too (opt-in — see below)
qf myapp collect ./qualflare-results --upload-artifacts=video,trace

# Warn instead of failing the job when a plan limit refuses the upload (opt-in — see below)
qf myapp collect results.xml --warn-on-plan-limit
```

Run `qf myapp collect --help` for the full flag list (`--branch`, `--commit`, `--environment`, `--timeout`, etc.).

### Collecting a directory with leftovers

`collect <dir>` uploads every report in the directory, which is what lets N sharded jobs write into
one place and merge into a single Launch. Reports carry a `runId` that every shard of one run shares
and different runs do not, so a file left over from an earlier run is recognised rather than merged:

```
$ qf myproj collect ./qualflare-results
ignored 1 file(s) from 1 earlier run(s) (--allow-mixed-runs to include them)
Processing 2 test result file(s)...
OK Test results collected successfully (launch #12; 48 tests: 46 passed, 2 failed, 0 skipped, 0 errors)
```

The run that just finished is uploaded; older files stay on disk untouched. There is nothing to
clear between runs. Pass `--allow-mixed-runs` to merge every run in the directory into one Launch
instead.

Reports written by a reporter too old to stamp a `runId` carry no run identity, so they are always
included — a mixed-version directory never loses live results.

### Heavy artifacts are opt-in, screenshots are not

The report itself always uploads, and so do **screenshots**. A **video or Playwright trace** only
uploads when you ask for it:

| | |
|---|---|
| flag | `--upload-artifacts=video`, `=trace`, or `=video,trace` |
| env | `QF_UPLOAD_ARTIFACTS=video,trace` |
| default | `image` — screenshots upload, video and traces do not |
| decline everything | `--upload-artifacts=none`, screenshots included |

Named kinds are **added** to the default, not swapped for it: `--upload-artifacts=video` uploads
video *and* screenshots. Turning screenshots off is what `none` is for, and `none` cannot be
combined with another kind — asking for both is rejected rather than silently resolved one way.

Screenshots differ from video for a reason. They are small, and they were always uploaded back when
inlining into the request body was their only route, so making them opt-in would have silently
stopped delivering them for everyone who never passed the flag.

A video is the largest thing in a report by an order of magnitude, and before v0.1.20 every one a
reporter wrote was uploaded with no way to decline. Nothing is dropped quietly: `collect` reports
what it skipped and the exact flag to include it.

```
skipped 2 video, 1 trace attachment(s): upload them with --upload-artifacts=trace,video
```

A skipped artifact is left out of the launch entirely rather than uploaded as an empty row, so a
gated run shows no unopenable placeholders. An artifact that was asked for but *failed* to upload is
different — it stays, so the failure is visible rather than hidden.

`collect` uploads only the files that are inside the report's own folder, or a folder below it. A
path in a `qualflare-json` report, an Allure attachment or a file under `--artifacts-dir` that leads
anywhere else, also through a symbolic link, is not uploaded, and `collect` says so:

```
skipping image attachment "screenshot" ("../shot.png"): it is outside the report's folder
```

The `@qualflare/*` reporters already write their files there. Keep the report and its files
together when you move them between CI jobs.

A full storage is different again. The server refuses a file that no longer fits and still saves
the results, so `collect` stops asking for files of that size or larger, keeps uploading smaller
ones that still fit, sends the results, and says once what was left out. The text after the count
is the server's own message:

```
warning: storage is full: 3 file(s) were not uploaded. Storage is full (1.2 GB of 1.0 GB). Results are still saved, but new files are not. Delete old runs, wait for run files older than 30 days to expire, or upgrade the plan.
```

A refused video or trace stays as a name-only row, like a failed upload. A refused screenshot is
left out of the launch.

A frozen workspace, one with more members or projects than its plan allows, accepts nothing new:
`collect` stops asking for upload slots after the first refusal, and the run ends with the
server's reason.

Traces additionally need an api-service that accepts `application/zip` on the attachment-upload
endpoint.

### Validate before uploading

Validate that `qf` can parse your files — useful as a pre-upload gate:

```bash
qf myapp validate results.xml
```

### Browse your test data

All read commands print JSON, so they pipe naturally to `jq` and work well with AI agents:

```bash
qf myapp suites list
qf myapp cases list --suite 5
qf myapp plans list
qf myapp launches list --milestone 3
qf myapp launch failures 12
qf myapp launch summary 12
qf myapp defects list --severity critical,high
qf myapp overview --days 28
```

`launch failures 12` lists the tests that failed in launch 12: the suite, name, tags and error of each,
and its file and line when the report recorded them.

`launch summary 12` is the exception to JSON: it prints a short Markdown report with the counts, the first
10 failed tests with their browsers, and links to them in Qualflare. It has no error texts, because they can
hold private data.

It also says which failures are new. Each failed test is compared with its own last 10 results on another
branch, in the same browser:

| In the report | On that branch, the test |
|---|---|
| **passed: new** | passed every time |
| failed 3 of the last 10 | passed the last time, but is unstable |
| also fails | failed the last time |
| no result yet | has no result in the last 50 launches |

In a pull request job of GitHub Actions, that is the branch the pull request goes into. Elsewhere it is the
launch's own branch. `--compare-with main` picks another one. It needs launches of that branch, so upload
the results of your `main` runs too.

In a GitHub Actions job it can also write the report as a comment on the pull request. The next run of the
same job updates that comment:

```yaml
jobs:
  test:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      pull-requests: write
    env:
      QF_TOKEN: ${{ secrets.QF_TOKEN }}
    steps:
      # ... check out the code, install qf and run the tests ...
      - name: Upload the results
        id: upload
        if: ${{ !cancelled() }} # also when a test failed
        run: echo "launch=$(qf myapp collect results.xml --output json | jq .launch)" >> "$GITHUB_OUTPUT"
      - name: Report on the pull request
        if: ${{ !cancelled() && steps.upload.outputs.launch }}
        run: qf myapp launch summary "$LAUNCH" --github-comment >> "$GITHUB_STEP_SUMMARY"
        env:
          LAUNCH: ${{ steps.upload.outputs.launch }}
          GITHUB_TOKEN: ${{ github.token }}
```

A problem with the comment, such as the missing permission, is a warning and never fails the job. Pull
requests from forks get no comment. In a matrix, give each job its own comment with `--comment-name`.

Run `qf myapp <command> --help` for pagination, filtering, and sorting options.

## CI/CD

CI and scripts sign in with an API token, not the browser. Add a single step after your test run. Store your token in a repository secret named `QF_TOKEN`:

```yaml
- name: Upload test results
  run: qf ci collect test-results/*.xml
  env:
    QF_TOKEN: ${{ secrets.QF_TOKEN }}
    QF_BRANCH: ${{ github.ref_name }}
    QF_COMMIT: ${{ github.sha }}
```

`qf` is a single static binary with no runtime dependencies. If you're using GitLab CI, CircleCI, Jenkins, or another platform, download the binary from [Releases](https://github.com/qualflare/qualflare-cli/releases/latest) and run the same command. `QF_TOKEN` is read from the environment by every command, kept in memory and never written to disk; `ci` is any identifier. On a runner that already stored a token, run `qf logout ci`. A job whose tests can legitimately be empty, such as an empty shard, needs `--allow-empty` (or `QF_ALLOW_EMPTY=true`); otherwise a report with no tests fails with exit 1 and nothing is uploaded. See [the CI/CD guides](https://docs.qualflare.com/docs/cli/ci-cd) for platform-specific snippets.

### Exit codes

| Code | Meaning | Retry? |
|------|---------|--------|
| `0` | Success | |
| `1` | Any other failure: a bad file or flag, a rejected report (`400`), an empty report | |
| `3` | The token is invalid or expired (`401`), the sign-in has ended, or it belongs to a different endpoint | No |
| `4` | A plan limit, a frozen workspace or another billing refusal (`402`), or access denied (`403`) | No |
| `5` | Not found (`404`) | No |
| `7` | Temporary, retry later: `429`, `5xx`, a network error or timeout, an answer that is not JSON. A failed upload may already be recorded: check the project's launches before uploading again | Later |

### Keeping CI green at a plan limit

When a workspace has reached a plan limit, the server refuses the upload and `collect` exits `4`, so
the CI job fails even if every test passed. If you would rather keep the job green, opt in:

| | |
|---|---|
| flag | `--warn-on-plan-limit` |
| env | `QF_WARN_ON_PLAN_LIMIT=true` (or `1`) |
| default | off: the refusal fails with exit code `4` |

`--warn-on-plan-limit=false` turns it off for one command when the variable is set.

With the option on, the refusal prints a warning with the server's reason to stderr and `collect`
exits `0`:

```
warning: test results were NOT uploaded: this workspace has reached a plan limit. Not failing the build because --warn-on-plan-limit or QF_WARN_ON_PLAN_LIMIT is set. Reason from Qualflare: Launches quota exceeded (100/100) [request_id: …]
```

**The results of that run are not in Qualflare.** All the files of one `collect`, shards included,
go up as one launch that is accepted or refused as a whole, so none of them arrived. Screenshots
upload before the report does, so some may already have been stored.

The option covers only the plan limits on monthly reports, test cases and test suites. Everything
else fails as usual: an invalid token, access denied, a frozen workspace, full storage, an inactive
subscription, a rejected report, network errors and server errors.

## Commands

| Command | Description |
|---------|-------------|
| `qf login <id> [token] [--no-browser] [--with-token]` | Sign in through the browser, or save an API token, for a project identifier |
| `qf logout <id>` | Remove saved credentials (revokes a browser sign-in) |
| `qf projects` | List all saved identifiers |
| `qf list-formats` | List all supported test frameworks |
| `qf version` | Print version information |
| `qf <id> collect [files...]` | Parse and upload test results |
| `qf <id> validate [files...]` | Parse and validate without uploading |
| `qf <id> suites\|cases\|plans\|launches\|defects\|clusters\|milestones ...` | Read project data |
| `qf <id> launch failures <seq> [--page N]` | The failed tests of one launch and why they failed, 20 per page |
| `qf <id> launch summary <seq> [--compare-with BRANCH] [--github-comment] [--comment-name NAME]` | A short Markdown report of one launch and its new failures, also as a comment on a GitHub pull request |
| `qf <id> overview [--days 7\|28]` | The dashboard's six numbers (success rate, flake rate, launch p90, automation, defects opened, launches) with their change and daily values |

Run `qf <command> --help` for flags and examples.

## Supported Frameworks

| Category | Frameworks |
|----------|-----------|
| **Generic (JUnit-compatible)** | JUnit, CTRF, Allure (`allure-results/`), `qualflare-json` (the Collect JSON written by every `@qualflare/*` reporter — playwright, cypress, cucumberjs, vitest, jest — for merging sharded-CI output) |
| **Unit Testing** | pytest, Go testing, Jest/Vitest, Mocha, RSpec, PHPUnit, TestNG |
| **BDD** | Cucumber, Karate |
| **UI / E2E / Mobile** | Playwright, Cypress, Selenium, TestCafe, Maestro, XCTest, Espresso, Detox, WebdriverIO, Appium, Flutter |
| **API Testing** | Newman (Postman), k6 |
| **Security** | OWASP ZAP, Trivy, Snyk, SonarQube |

Format is auto-detected from the filename and file content. Pass `--format <name>` to override. Run `qf list-formats` for all valid format names.

Any framework that emits standard JUnit XML — NUnit, MSTest, xUnit.net, Robot Framework, and others — can be uploaded using `--format junit`. Because all JUnit emitters share the same XML schema, use `--format <name>` (or a recognizable filename like `maestro-results.xml`) to disambiguate Maestro, XCTest, Espresso, and TestNG outputs from generic JUnit.

### Allure

Already writing Allure results? Point `qf` at the results directory — no reporter change:

```bash
pytest --alluredir=allure-results
qf myapp collect allure-results/
```

Any framework's Allure 2 adapter works (allure-pytest, allure-junit5, allure-testng,
allure-playwright, allure-cucumber-jvm, …). The directory is read as one input, so
retries (a second `*-result.json` with the same `historyId`) become attempts on one test
and a failed-then-passed test is marked flaky. The launch is labelled with the framework
that ran the tests, taken from each result's `framework` label.

Mapped: status (`broken` → error), the `parentSuite > suite > subSuite` path, labels,
tags, severity, links, nested steps, parameters (honouring `masked` and `hidden`), and
attachments (screenshots, videos and Playwright traces go through the artifact upload;
other small files are inlined). Not yet read: `*-container.json` fixtures — a failing
fixture already marks its test `broken`, so statuses are still right.

### Flutter

Flutter's test runner has no pluggable reporter, so `qf` reads its built-in JSON stream:

```bash
flutter test --file-reporter json:flutter-results.json
qf myapp collect flutter-results.json

# integration_test on a device: the stream never names the device
flutter test integration_test/ -d <device> --file-reporter json:flutter-results.json
qf myapp collect flutter-results.json --platform android   # or ios
```

Widget, unit and `integration_test` results are uploaded with their failure messages, per-attempt retries and `print` output.

### XCTest and XCUITest

On a Mac with Xcode 16 or later, collect the result bundle itself:

```bash
xcodebuild test -scheme MyApp -destination 'platform=iOS Simulator,name=iPhone 17' \
  -resultBundlePath TestResults.xcresult
qf myapp collect TestResults.xcresult --platform ios
```

Each test is uploaded with its failure messages, activities as steps, attachments, and one
attempt per retry; a test that failed and then passed is marked flaky. Steps are those of the
attempt that decided the result. A test keeps at most 50 attachments, those recorded with a
failure first. Screen recordings are videos, so they need `--upload-artifacts=video`.

Reading a bundle needs `xcresulttool`, which only Xcode has. To upload from another machine,
convert the bundle to JUnit XML on the Mac that ran the tests, for example with
[xcresultparser](https://github.com/a7ex/xcresultparser). The XML holds less than the bundle:
no steps or attachments, only the first failure of a test, and not every Swift Testing test:

```bash
xcresultparser -o junit TestResults.xcresult > junit.xml
qf myapp collect junit.xml --format xctest --platform ios
```

Use one of the two for a project: they name suites and tests differently, so switching starts
a new history for each test.

### Framework artifacts on disk

Some frameworks write screenshots, videos and logs to a directory rather than
into the results file. `--artifacts-dir` attaches those to the matching cases:

```bash
# Detox: the artifacts root, or one <configuration>.<timestamp> run inside it
qf myapp collect jest-results.json --artifacts-dir ./artifacts
```

Screenshots upload by default. Videos and device logs do not — pass
`--upload-artifacts=video,trace` for those. A video is the largest thing in a
report by an order of magnitude, and a device log from a real app is the
artifact most likely to carry customer data, so neither is a surprise by
default.

The directory is never guessed: without the flag, nothing is scanned.

## Configuration

Credentials are stored per identifier in `config.toml` (permissions `0600`), in the user configuration directory:

| OS | Path |
|----|------|
| macOS | `~/Library/Application Support/qualflare/config.toml` |
| Linux | `$XDG_CONFIG_HOME/qualflare/config.toml`, or `~/.config/qualflare/config.toml` when `XDG_CONFIG_HOME` is unset |
| Windows | `%AppData%\qualflare\config.toml` |

It holds access and refresh tokens, so treat it like an SSH key.

Key environment variables:

| Variable | Description |
|----------|-------------|
| `QF_API_URL` | Override the API endpoint (`https`, or `http` on loopback) |
| `QF_VERBOSE` | Set to `true` for debug request/response logging |
| `QF_BRANCH` / `QF_COMMIT` | Git context (auto-detected from common CI vars if unset) |
| `GITHUB_*` | In a GitHub Actions job on github.com, `collect` sends the address of the workflow run and the number of its pull request with every report format, so the launch leads back to them. A report that names another run keeps its own. The job's id goes with it, and the pull request comment names the job beside each launch |
| `QF_JOB_NAME` | Name of the GitHub Actions job, instead of its id. All jobs of a matrix have the same id, so set it there, for example `e2e (${{ matrix.browser }})`. [Qualflare's action](https://github.com/Qualflare/qualflare-action) needs no such line: it passes the matrix itself |
| `QF_COMMIT_MESSAGE` | Commit message used to name the launch by its subject line. If unset it is detected from CI variables, GitHub's event file or git; pull-request builds use the request's title where the CI provides one, otherwise nothing is sent |
| `QF_NO_COMMIT_MESSAGE` | Set to `true` or `1` to send no commit message at all, even if `QF_COMMIT_MESSAGE` is set |
| `QF_WARN_ON_PLAN_LIMIT` | Set to `true` or `1` to warn instead of failing when a plan limit refuses the upload. See [Keeping CI green at a plan limit](#keeping-ci-green-at-a-plan-limit). |
| `QF_ALLOW_EMPTY` | Set to `true` or `1` to accept report files that hold no tests (same as `--allow-empty` on `collect` and `validate`). Without it, a report set with 0 tests uploads nothing and exits 1. |
| `QF_ENVIRONMENT` | Environment uid to upload into. Overrides the environment recorded in a `qualflare-json` report; `--environment` overrides both. Falls back to `development`. |

Run `qf --help` for the full list of flags and environment variables.

## Contributing & License

Contributions are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md) for dev setup, commit conventions, and the PR checklist.

Licensed under the [Apache License 2.0](LICENSE).
