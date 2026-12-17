# rbx-www-archiver-daemon

[![Go Build](https://github.com/nikita-petko/rbx-www-archiver-daemon/actions/workflows/build.yml/badge.svg)](https://github.com/nikita-petko/rbx-www-archiver-daemon/actions/workflows/build.yml)
[![Go Test](https://github.com/nikita-petko/rbx-www-archiver-daemon/actions/workflows/test.yml/badge.svg)](https://github.com/nikita-petko/rbx-www-archiver-daemon/actions/workflows/test.yml)
[![Build Docker Image](https://github.com/nikita-petko/rbx-www-archiver-daemon/actions/workflows/build-docker.yml/badge.svg)](https://github.com/nikita-petko/rbx-www-archiver-daemon/actions/workflows/build-docker.yml)
[![License: Apache-2.0](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)

## Brief description

`rbx-www-archiver-daemon` is a Go application that periodically captures
configured Roblox web pages and their frontend assets. It can run once for a
manual crawl or repeat at a configured interval, storing page responses,
JavaScript and CSS bundles, source maps, and recovered sources in a local
archive.

## Detailed description

The page registry defines the routes to request, their expected page
identities, access profiles, and expected HTTP status codes. For each selected
page/profile, the crawler validates the response, discovers allowed bundle
links and recursive JavaScript dependencies, and captures related assets
within per-page and per-run limits. Page and asset results are recorded with
metadata so that incomplete captures are distinguishable from successful
ones.

The archive can preserve each crawl historically or keep stable paths for
Git-friendly diffs. Captured source maps are parsed, and recovered source files
from successful page/profile runs are combined into a source tree. Optional
local Git commits and GitHub pushes provide versioned or remote storage; these
integrations are independent of whether the process runs once or as a daemon.

## Pipeline

1. Load and validate the page registry and page-name map, select enabled
   pages/profiles, and verify Roblox authentication if authenticated pages
   were selected.
2. Fetch each page and validate its HTTP status and observed identity.
3. Filter bundle links against the configured policy, perform change
   detection, and capture bundles, recursive dependencies, source maps, and
   configured additional assets within the crawl limits.
4. Prepare page artifacts and the combined source tree. Publish only complete
   results as successful state; record failed or incomplete attempts
   separately.
5. Optionally commit completed archive changes to local Git and synchronize
   successful commits to GitHub.
6. Exit after one crawl with `--pulse`, or repeat work at `--interval`.

## Features

### Application features

- Select pages and access profiles from JSON configuration, with page identity
  and expected-status validation.
- Capture and recursively discover JavaScript dependencies, CSS bundles, and
  source maps. Bundle and source-map capture limits prevent unbounded work.
- Detect unchanged pages before recapturing assets. The optional
  bundle-links-only mode compares filtered script and stylesheet URLs instead
  of page content.
- Bound page concurrency, asset concurrency, response sizes, per-page asset
  bytes, and retained asset-buffer memory.
- Choose historical or stable Git-oriented archive paths, and choose the
  default combined-source format or a sources-only tree.
- Show live terminal progress where supported and print a crawl summary with
  page, HTTP, asset, memory, timing, and Git results.
- Run as a one-shot command or as a recurring daemon; optionally commit locally
  and push successful commits to GitHub.

### Repository features

- **Vendored Go modules** for reproducible builds using the checked-in
  dependency tree.
- **Cross-compilation Makefile targets** — debug and release builds for Linux,
  macOS, and Windows across `x86`, `x64`, `arm`, and `arm64`.
- **Docker image build** — builds a Linux x64 release binary and removes the
  source tree from the final image.
- **GitHub Actions**:
  - [`build.yml`](.github/workflows/build.yml) runs `go mod tidy`, refreshes the
    vendor tree, runs `go vet`, builds a release binary, and creates a GitHub
    Release on pushes to `master`.
  - [`build-docker.yml`](.github/workflows/build-docker.yml) builds and pushes a
    Docker image on pushes to `master` and supports manual dispatch.
- **Apache License 2.0**.

## Requirements

- [Go 1.25+](https://go.dev/dl/) (see `src/go.mod`)
- [GNU Make](https://www.gnu.org/software/make/)
- A POSIX-compatible shell for Make recipes
- Docker (optional, for building or running a container image)

## Building

1. Clone the repository:

   ```sh
   git clone git@github.com:nikita-petko/rbx-www-archiver-daemon.git
   cd rbx-www-archiver-daemon
   ```

2. Build a debug binary:

   ```sh
   make build-debug
   ```

   For a release build, use `make build-release`. The build targets use the
   checked-in vendor tree and do not update dependencies. Run `make vendor`
   explicitly after changing Go dependencies. Override the target platform with
   `GOOS` and `GOARCH`, for example:

   ```sh
   make build-release GOOS=linux GOARCH=amd64
   ```

   Useful Make targets:

   | Target | Description |
   | --- | --- |
   | `build-debug` | Debug build for the detected host OS and architecture |
   | `build-release` | Release build with stripped symbols |
   | `install` | Build and install the release binary to `/usr/local/bin` by default; override with `PREFIX` or `BINDIR`, and stage with `DESTDIR` |
   | `build-debug-<arch>` / `build-release-<arch>` | Build one of `x86`, `x64`, `arm`, or `arm64` |
   | `build-debug-all` / `build-release-all` | Build all supported architectures |
   | `build-docker` | Build a Docker image; CI also pushes the image |
   | `fmt` | Format Go source files |
   | `test` | Run `go vet` and race-enabled unit tests |
   | `vendor` | Run `go mod tidy` and update `src/vendor/` |

   Build outputs are placed under `bin/<debug|release>/<os>/<arch>/`.

### Building with Docker

```sh
make build-docker IMAGE_NAME=mfdlabs/rbx-www-archiver-daemon
```

Or build and run the image directly:

```sh
docker build -t rbx-www-archiver-daemon -f Dockerfile .
docker run --rm \
  rbx-www-archiver-daemon --pulse
```

The Docker image contains a release executable and expects its runtime
configuration to be supplied through flags or environment variables.

## Usage

Run `bin/debug/<os>/<arch>/rbx-www-archiver-daemon --help` for flag help, or
run from source:

```sh
cd src
go run -mod=vendor main.go --help
```

### systemd timer

The `systemd/` directory contains a one-shot service and a persistent timer
that runs it every five minutes. Install the release binary, create the
dedicated service account, and install the page configuration and units:

```sh
sudo make install
sudo useradd --system --home-dir /var/lib/rbx-www-archiver-daemon \
  --create-home --user-group --shell /usr/sbin/nologin rbx-www-archiver
sudo install -d -m 0755 /etc/rbx-www-archiver-daemon
sudo install -m 0644 config/page-registry.json \
  /etc/rbx-www-archiver-daemon/page-registry.json
sudo install -m 0644 config/path-page-names.json \
  /etc/rbx-www-archiver-daemon/path-page-names.json
sudo install -o root -g root -m 0600 etc/rbx-www-archiver-daemon.env.example \
  /etc/rbx-www-archiver-daemon.env
sudo install -m 0644 systemd/rbx-www-archiver-daemon.service \
  systemd/rbx-www-archiver-daemon.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now rbx-www-archiver-daemon.timer
```

The timer catches up one missed run after downtime. Edit
`/etc/rbx-www-archiver-daemon.env` to choose profiles or routes; set
`ROBLOX_AUTH_COOKIE` only for authenticated crawls. Keep the file root-readable
only because it may contain credentials. It uses systemd `EnvironmentFile`
syntax, not shell syntax. Check logs with
`journalctl -u rbx-www-archiver-daemon.service`.

The page registry and path-to-page-name map are loaded at startup. From `src`,
pass their repository-root paths explicitly when running the daemon:

```sh
go run -mod=vendor main.go \
  --page-registry ../config/page-registry.json \
  --page-name-map ../config/path-page-names.json
```

The checked-in configuration targets production (`www.roblox.com`) and maps
concrete routes and profiles to their expected page identities.
Each registry page has one `key` and a nonempty `profiles` array, for example
`"profiles": ["unauthenticated", "authenticated"]`. Each listed profile
produces a separate crawl and archive state. Other page settings apply to all
listed profiles. Page-name map entries likewise use `profiles`; entries for the
same URL can specify different names for disjoint profiles. Replace the former
`access_profile` field with `profiles` in both configuration files.
Registry pages may set `expected_status_code` (200-599); it defaults to 200.
The response must match exactly, and an expected status is not retried.
`--page-keys` and `--access-profiles` (or `PAGE_KEYS` and
`ACCESS_PROFILES`) accept comma-separated values. An empty page-key list
selects all enabled pages matching the chosen profiles. Omitted profiles
default to unauthenticated only when `ROBLOX_AUTH_COOKIE` is absent or empty,
and to both profiles otherwise. An authenticated-only selection requires a
valid cookie; when both profiles are selected, a missing or invalid cookie
produces a warning and skips authenticated pages. Authentication is verified
against `https://users.roblox.com/v1/users/authenticated` before each batch.
`--max-concurrency` /
`MAX_CONCURRENCY` sets the global page/profile run limit and defaults to `1`.
`--max-asset-concurrency` / `MAX_ASSET_CONCURRENCY` limits concurrent asset
requests per page run (default `4`; set to `1` for sequential fetching).
With multiple page runs, total concurrency can reach the product of both limits.
`--batch-mode` / `BATCH_MODE` fetches all selected pages before processing
bundles, then fetches each recursive bundle-dependency depth together. This can
improve throughput across pages but retains page HTML and fetched bundle bodies
until publication, so it uses more memory. It is disabled by default.
Identical asset requests are coalesced and successful results are reused within
each batch, with access profile, locale, credentials, redirect policy,
validators, and response limit kept separate. The shared cache holds at most
1,024 entries and 50 MiB; each page still applies its own capture limits.
Each page response is logged to the console with its registry key, profile,
and HTTP status; requests that fail before a response are logged separately.
During a crawl, an interactive Linux or macOS terminal with a usable `TERM`
shows a progress bar on its bottom row. The percentage is an approximate
estimate combining page completion with bundle and source-map processing;
it can decrease as more work is discovered. Completed page counts include
failures, and bundle and source-map reference totals grow during discovery.
The display also distinguishes pages waiting for publication from the page
currently publishing,
HTTP fetches and batch cache reuse when terminal width permits. It is disabled
for redirected output and unsupported terminals, leaving ordinary logs intact.
On narrower terminals, `B` and `M` denote bundle and source-map references.
`--change-detection-bundle-links-only` / `CHANGE_DETECTION_BUNDLE_LINKS_ONLY`
opts into change detection based only on the filtered, allowed script and
stylesheet bundle URLs. Link order does not matter; page text, identity, and
bundle bytes at unchanged URLs are ignored, so this mode can miss meaningful
server-rendered or asset-content updates. It is disabled by default.
At the end of each batch, default-level logs summarize elapsed time (including
profile selection and authentication), page outcomes and identities, HTTP
responses, snapshots and changes, asset and source-map outcomes, truncation,
and Git/sync results. Counts for bundles, maps, and sources are observations
per page, not unique files. Asset fetches count shared HTTP fetch operations
(not retries or redirects); response bytes count bodies read by those
operations. Per-page asset budget requests and bytes can count a shared
response more than once, as can the content-byte totals for bundles, maps,
sources, and misc assets. HTML bytes count page bodies read, not headers or
authentication traffic. A preflight failure is summarized separately.
The timing summary reports sums of per-page wall times for page reads, capture,
publication-lock waits, preparation, Git checks, source comparison, publication,
commit/state updates, sync, and cleanup. These phases can include CPU, network,
and filesystem work; overlapping pages can make totals exceed batch elapsed time.
Multi-page runs serialize publication only after capture; network and asset
capture remain concurrent across workers.
Git integration commits successful page changes once per crawl batch instead
of once per page/profile. Per-page state is available to later pages while the
batch is preparing so combined source trees remain correct.
Within Git batch mode, page state files use unsynced temporary writes; the
batch commit and existing durable state API retain normal rollback/durability
behavior.
Domain allowlists accept exact hosts, `*.example.com` (any subdomain, but not
the apex), or `*` (any host). The production asset allowlist uses `*`, allowing
HTTP(S) assets and redirects to any host, including private or local addresses;
use narrower patterns when that access is not intended. The page allowlist
remains restricted to `www.roblox.com`. Authenticated requests retain their
HTTPS and cookie/redirect restrictions.
The configured source-map host mapping replaces the obsolete
`sourcemaps.rbxcdn.com` endpoint with the approved `js.rbxcdn.com` endpoint,
preserving path and query. Both hosts must be allowlisted; mappings apply only
to HTTPS source-map references, not bundles or other assets. Metadata retains
the original URL and the retrieval URL. A denied retrieval is recorded as a
failure; the crawler does not switch endpoints to bypass the denial.
The registry's `skip_source_map_hosts` list accepts exact or wildcard
hostnames. Matching source maps are recorded as intentionally skipped without
requesting them; this does not skip the page or its bundles and does not make
the crawl incomplete. The production registry skips
`internal-assets.rbxcdn.com`.

Failed attempts are recorded as JSON under `failures/`; with a Git-managed
archive, these records are kept in `.git/archiver-run-failures/`. They never
advance the last-success state.

`--archive-layout` / `ARCHIVE_LAYOUT` selects `historical` (default) or `git`.
Historical layout keeps each crawl in a dated directory. Git layout uses stable
paths and removes obsolete files, so commits show modifications and deletions.
Git integration is independent of the layout; using Git layout without it
emits a warning because later crawls can permanently overwrite files.
With Git integration enabled, a complete crawl with unchanged raw page, bundle,
source-map and captured asset content and an unchanged combined source tree
does not create a commit or redundant snapshot, even in historical mode.
Crawler metadata and list ordering alone do not count as updates. The previous
successful state and validators remain in place; GitHub sync is still retried
when enabled. Changes to raw file bytes, source layout, or archive layout are
preserved as updates.

Pages use `pages/<observed-name>/<profile>/<registry-key>/`; unidentified
pages use `misc-pages/<snake-case-key>/<profile>/<registry-key>/`. The registry
key prevents routes with the same identity from overwriting one another.
Bundles use `bundles/<bundle-name>/<profile>/<registry-key>/`, and
optional misc assets use `misc-assets/<snake-case-key>/<profile>/<registry-key>/`.
Historical mode inserts a `<url-hash>/` and appends the crawl ID to bundle paths.
`--omit-registry-key-from-paths` / `OMIT_REGISTRY_KEY_FROM_PATHS=true` removes
the registry-key segment from page, bundle, and misc asset paths. This can make
same-identity routes or same-name bundles share paths. In Git layout, the next
successful complete crawl removes the superseded paths.
The combined source tree
is `sources/<crawl-id>/` in historical mode and `sources/current/` in Git mode.
It combines the latest successful contribution of every page/profile, retaining
distinct conflicting contents and page provenance. Contributions are stored
under `state/source-contributions/`; existing legacy snapshots can supply
earlier contributions without being modified.
Webpack source paths are normalized before grouping: the `webpack://` prefix
and relative path markers are removed, while a named webpack namespace is
preserved. Common package names such as `.pnpm` and `@scope` remain intact;
unsafe path segments are sanitized. The next successful crawl rebuilds the
combined tree from saved contributions using this normalization.

`--source-layout` / `SOURCE_LAYOUT` selects the combined source-tree format
independently of the archive layout. `default` retains the `files/`,
`conflicts/`, and `metadata.json` structure with provenance. `sources-only`
writes only source files at their recovered paths, deduplicating identical
contents at each path. Distinct contents for the same path are kept alongside
the original as, for example, `file.<short-sha256>.ts`. The un-suffixed
version is selected deterministically by content hash, so it can change when
the set of versions changes. Hashes are lengthened if needed to avoid path
collisions; file/directory conflicts also require a suffixed filename. In Git
layout, an identical combined tree is reused instead of rewritten for each page.
Sources are still combined from the latest successful contribution of each page/profile,
not every historical crawl, and provenance remains in the contribution state.
Temporary staged bundle, source-map, page, metadata, source, and combined-source files
are written without per-file fsync barriers; successful state and failure records retain
their explicit fsync protection.

Incomplete runs do not update successful state or the combined source tree;
Git-layout incomplete artifacts are written under `failures/artifacts/`.
Git integration refuses to overwrite uncommitted or ignored changes in paths
it updates. Existing archives and the former `current/` view are not migrated
or deleted.
Recursive bundle discovery is limited to eight nested levels; deeper
references are recorded as skipped rather than fetched. See the
[one-shot run example](#example-one-shot-run) for a sample command.

Per-run bounds can be raised with `--max-assets-per-run` (default 100),
`--max-bundle-references-per-page` (100), `--max-asset-response-bytes`
(10 MiB), and `--max-asset-run-bytes` (50 MiB). Their environment variables
are the uppercase flag names with underscores. URLs for JavaScript outside the
asset allowlist are recorded as excluded, not fetched, and do not by themselves
make the run incomplete. Invalid URLs, permitted-asset failures, and truncated
captures still prevent success.
Recursive JavaScript discovery follows literal imports, `require`, workers,
`importScripts`, and `.src` assignments. It does not infer URLs from arbitrary
strings or concatenated expressions, so dynamically constructed URLs may be missed.
Inline `data:` source maps are decoded without a network request, subject to the
per-asset size and source-map count limits. Their decoded bytes are archived
alongside the bundle; metadata and source provenance identify each data URL as
`inline:sha256:<digest>` to avoid duplicating its contents.

For diagnostics, add `-v=51` for page-run, capture, and Git lifecycle logs;
`-v=52` adds per-asset and source-map results; `-v=53` adds HTTP attempts,
response codes, and retry decisions. The default verbosity is 50. Diagnostic
URL labels include the host and a short URL hash, not the path, query, headers,
or response body.

The production registry includes concrete game, community, user, event, catalog,
badge, and keyword-search routes for both profiles. The ID-based profile route
uses `/users/<id>/profile`; optional SEO names are omitted and redirects are
followed. It also includes bundle, developer-product, game-pass, and private-server
examples. Pages with empty or absent internal names are archived as misc pages;
bundle discovery still runs. `/giftcards-us` uses the `giftCardsLanding` name;
its private source maps are skipped by the configured source-map host policy.
`/supported-browsers` has no internal page name tag, and `/request-error` has
an empty internal page name.
A specific `/charts/{chartName}` is not configured; the parameterless
`/charts` and authenticated own-user routes
`/users/profile`, `/users/friends`, and `/users/inventory` are already
configured. The registry uses `/spotlight/horror` as a representative of
the otherwise identical spotlight pages. Unknown spotlight names redirect to `/request-error?code=404`;
fallback responses may have an empty page identity. Page responses must match
the registry's `expected_status_code` (default 200); `/request-error` expects
its default HTTP 500 response. An unexpected HTTP 404 remains a failed page.
Staging (`www.sitetest1.robloxlabs.com`) and development
(`www.sitetest3.robloxlabs.com`) are not configured.

For an explicitly authorized authenticated profile, provide the raw Roblox
authentication cookie through `ROBLOX_AUTH_COOKIE` using a secure secret
source. It is sent only over HTTPS and is not written to archive metadata or
logs.

Local Git archiving is optional. Enable it with
`--git-integration-enabled` or `GIT_INTEGRATION_ENABLED=true`; the archive root
must have Git installed and a configured `user.name` and `user.email`. The
crawler initializes the archive root as its own repository and commits only
completed page/profile runs. It refuses to use an archive root nested inside
another repository or to commit when the Git index already has staged changes.
By default, commits include all archive artifacts except `state/`; state files
are still written locally for crawl continuity. Set `--git-commit-filter` or
`GIT_COMMIT_FILTER` to a comma-separated selection such as
`bundle:js,bundle:metadata,page:html`. Supported selectors include `bundles`
or `bundle:js`, `bundle:css`, `bundle:metadata`, `bundle:source-map`; `pages`
or `page:html`, `page:metadata`; and `misc-assets`, `sources`, or `state`.
Providing selectors includes only matching files; use `all` to include state
and every other archive artifact. Set `--git-commit-categorization` or
`GIT_COMMIT_CATEGORIZATION=true` to split selected artifacts into separate
commits for pages, bundles, miscellaneous assets, sources, and state.

GitHub synchronization is also optional and requires local Git integration.
Enable it with `--github-integration-enabled` or
`GITHUB_INTEGRATION_ENABLED=true`, then set `GITHUB_REMOTE_URL` to an HTTPS or
SSH URL on `github.com`. For HTTPS, provide `GITHUB_USERNAME` and the token
through `GITHUB_TOKEN` (the token is environment-only; there is no token flag).
For SSH, set `GITHUB_SSH_KEY_PATH` and use an SSH remote; do not set HTTPS
credentials at the same time. Before each crawl, the local archive is
automatically fetched and fast-forwarded from the remote, allowing the same
archive to be used safely on multiple machines. Tracked local changes or
diverged history stop the crawl rather than being overwritten. A remote push
failure does not undo a successful local archive commit. The attempt result is
recorded outside the archive worktree under `.git/archiver-sync-status/`.

### Example: one-shot run

From the repository root, this captures the configured `landing` page for the
unauthenticated profile and exits:

```sh
cd src
go run -mod=vendor main.go \
  --page-registry ../config/page-registry.json \
  --page-name-map ../config/path-page-names.json \
  --page-keys landing \
  --access-profiles unauthenticated \
  --archive-root ../archive \
  --pulse
```

Omit `--pulse` to run repeatedly at the configured interval (five minutes by
default). Environment variables can be used instead of flags; when both are
set, the environment variable takes precedence.

### Application flags and environment variables

The following options configure the current application. Size values are in
bytes and durations use Go duration syntax, such as `30s` or `5m`. Path
defaults are relative to the process working directory.

| Flag | Environment variable | Default / purpose |
| --- | --- | --- |
| `--help` | — | Print help |
| `--pulse` | — | Run once and exit |
| `--interval` | `INTERVAL` | `5m`; delay between daemon runs |
| `--page-registry` | `PAGE_REGISTRY_PATH` | `config/page-registry.json` |
| `--page-name-map` | `PAGE_NAME_MAP_PATH` | `config/path-page-names.json` |
| `--page-keys` | `PAGE_KEYS` | Empty selects all enabled pages |
| `--access-profiles` | `ACCESS_PROFILES` | Empty selects unauthenticated, plus authenticated when a cookie is set |
| `--max-concurrency` | `MAX_CONCURRENCY` | `1` page/profile runs |
| `--max-asset-concurrency` | `MAX_ASSET_CONCURRENCY` | `4` simultaneous asset requests per page |
| `--batch-mode` | `BATCH_MODE` | `false`; batch page and recursive bundle work |
| `--download-roblox-sources` | `DOWNLOAD_ROBLOX_SOURCES` | `false`; fetch listed sources from Roblox |
| `--change-detection-bundle-links-only` | `CHANGE_DETECTION_BUNDLE_LINKS_ONLY` | `false`; compare filtered script/stylesheet links only |
| `--max-assets-per-run` | `MAX_ASSETS_PER_RUN` | `100` assets per page/profile; `0` is unlimited |
| `--max-bundle-references-per-page` | `MAX_BUNDLE_REFERENCES_PER_PAGE` | `100` initial bundle links; `0` is unlimited |
| `--max-asset-response-bytes` | `MAX_ASSET_RESPONSE_BYTES` | `10485760` (10 MiB) per response; `0` is unlimited |
| `--max-asset-run-bytes` | `MAX_ASSET_RUN_BYTES` | `52428800` (50 MiB) per page/profile; `0` is unlimited |
| `--max-committed-memory-bytes` | `MAX_COMMITTED_MEMORY_BYTES` | `0` (disabled); retained asset-buffer budget and best-effort Go runtime limit |
| `--archive-root` | `ARCHIVE_ROOT` | `archive` |
| `--archive-layout` | `ARCHIVE_LAYOUT` | `historical`; or `git` for stable paths |
| `--source-layout` | `SOURCE_LAYOUT` | `default`; or `sources-only` |
| `--omit-registry-key-from-paths` | `OMIT_REGISTRY_KEY_FROM_PATHS` | `false` |
| `--git-integration-enabled` | `GIT_INTEGRATION_ENABLED` | `false` |
| `--git-commit-filter` | `GIT_COMMIT_FILTER` | Empty commits all artifacts except state |
| `--git-commit-categorization` | `GIT_COMMIT_CATEGORIZATION` | `false`; split commits by artifact category |
| `--github-integration-enabled` | `GITHUB_INTEGRATION_ENABLED` | `false`; requires local Git integration |
| `--github-remote-url` | `GITHUB_REMOTE_URL` | Empty; GitHub HTTPS or SSH remote |
| `--github-username` | `GITHUB_USERNAME` | Empty; HTTPS authentication |
| `--github-ssh-key-path` | `GITHUB_SSH_KEY_PATH` | Empty; SSH authentication |
| `--alert-url-base` | `ALERT_URL_BASE` | Empty; base URL for uploaded-object links in alerts |
| `--sendgrid-api-key` | `SEND_GRID_API_KEY` | Empty; enables SendGrid configuration |
| `--sendgrid-from` | `SEND_GRID_FROM` | Required with SendGrid |
| `--sendgrid-from-email` | `SEND_GRID_FROM_EMAIL` | Required with SendGrid |
| `--sendgrid-mailing-list` | `SEND_GRID_MAILING_LIST` | Required with SendGrid; comma-separated addresses |
| `--sns-topic-arn` | `SNS_TOPIC_ARN` | Empty; enables AWS SNS configuration |
| `--aws-credentials-from-profile` | `AWS_CREDENTIALS_FROM_PROFILE` | `false`; use the AWS profile chain instead of access-key environment variables |
| `--discord-webhook-uri` | `DISCORD_WEBHOOK_URI` | Empty; Discord webhook |
| `--discord-alert-role-id` | `DISCORD_ALERT_ROLE_ID` | `0`; role to mention in Discord alerts |

Authentication and some integration credentials are environment-only:
`ROBLOX_AUTH_COOKIE` supplies the Roblox cookie, `GITHUB_TOKEN` supplies the
GitHub HTTPS token, and `AWS_ACCESS_KEY` plus `AWS_SECRET_ACCESS_KEY` supply
AWS credentials when profile-based credentials are disabled. Keep these
values in a secure secret store rather than command-line arguments. Alert
providers can be configured, but the current crawl workflow does not emit
alerts.

### Cache layout

There is no persistent HTTP response cache or build-ID cache. During a crawl,
successful asset responses may be shared between compatible page requests;
that response cache is limited to 1,024 entries and 50 MiB. Previously
archived bundle content read for conditional-request handling has a separate
in-memory cache with the same limits. Both caches are discarded when the crawl
finishes; their 50 MiB limits are independent.

Persistent crawl continuity is stored under `<archive-root>/state/`, including
the last-success state, validators, and source contributions. These are
archive state files, not a reusable HTTP response cache. Failed attempts are
stored under `failures/` (or `.git/archiver-run-failures/` for Git-managed
archives), and do not advance successful state.

## Project layout

| Path | Purpose |
| --- | --- |
| `src/` | Go module and application entry point |
| `src/archive/` | Archive layouts, state, publication, and Git/GitHub integration |
| `src/bundle/` | Bundle discovery and dependency scanning |
| `src/crawler/` | Page selection, capture orchestration, limits, progress, and summaries |
| `src/flags/` | CLI flags and environment-variable configuration |
| `src/http/` | HTTP client setup and redirect policy |
| `src/html/` | Page HTML parsing and identity/link extraction |
| `src/registry/` | Page registry and page-name map loading/validation |
| `src/sourcemap/` | Source-map parsing and source extraction |
| `src/alerting/` | Optional SNS, SendGrid, and Discord alert adapters |
| `config/` | Production page registry and path-to-page-name map |
| `bin/` | Generated debug and release build outputs |
| `.github/workflows/` | Build, test, and Docker GitHub Actions |
| `Dockerfile`, `Makefile` | Container image and local build/test targets |

## License

```txt
Copyright 2023 Nikita Petko <petko@vmminfra.net>

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
```
