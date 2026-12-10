# Roblox WWW crawler specification

> **Status:** Proposed design based on the brainstorming notes and the existing `next-pages-router-crawler` repository. The Roblox-specific registry, identity handling, and archive layout described here are new requirements, not features confirmed to exist in the repository.

## 1. Purpose and scope

Build a Go crawler that archives selected Roblox WWW pages, their JavaScript bundles, and source files recovered from source maps. Each crawl run is scoped to **one configured page and one access profile**—authenticated or unauthenticated—so pages can be checked and updated independently.

The crawler should:

- Fetch only pages and assets covered by an explicitly maintained registry and domain allowlist.
- Record which internal page identity the server returned, so experiments and server-driven UI variants are not mistaken for the control page.
- Detect page and bundle changes without relying on a Next.js build ID.
- Preserve crawl metadata and history rather than silently replacing prior observations.
- Optionally use built-in Git integration to commit archive runs and GitHub integration to synchronize them; no external workflow is required for either operation.
- Fetch and archive source maps only from endpoints the crawler is authorized to access. A host rewrite or proxy must not be used to evade an access restriction; if an endpoint denies access, require an approved retrieval method.

Authenticated crawling must use an explicitly authorized account and securely managed credentials. It must not attempt to bypass access controls.

## 2. Crawling configuration

Maintain two related, checked-in configuration sets:

### Page registry

The registry is the authoritative list of pages to crawl. Each entry should include:

- A stable page key.
- The requested URL or route.
- The access profile: authenticated or unauthenticated.
- An optional expected control-page identity.
- Optional request settings needed for a reproducible crawl, such as locale.
- An optional `archive_misc_assets` setting, defaulting to false, to capture assets from successful pages with no detected page identity.
- An enabled/disabled state and an optional note describing the page’s purpose.

The registry should be explicit rather than inferred from a site-wide build manifest. A registry change should be reviewable and should not cause the crawler to discover or crawl arbitrary routes.

### Path-to-page-name map

Map each configured route and access profile to its **expected control-page name**. This is a comparison baseline, not a substitute for the identity observed in the response.

The crawler reads the `page-meta` element’s `data-internal-page-name` value from the HTML head and records it as the observed identity. If it differs from the configured control identity, treat the response as a distinct variant. Do not silently file it as the control page.

### Optional Git and GitHub integration

Git integration is optional. When enabled, the crawler manages the local archive repository and commits completed page/profile runs. GitHub integration is also optional and synchronizes the local repository with a configured GitHub remote; it requires Git integration to be enabled.

GitHub authentication may use an HTTPS username and personal access token (the token is supplied as the password), or an SSH key. Do not use or store an account password. Keep tokens and private keys in a secret store or environment-provided credential mechanism; never place them in checked-in configuration, archive metadata, or logs. Record remote-sync status separately from local archive success so a failed push does not discard a locally committed snapshot.

## 3. Page identity and experiment handling

For every successful page response, record:

- Requested URL and final URL after redirects.
- Access profile and registry key.
- Expected control-page name, if configured.
- Observed `data-internal-page-name`.
- Whether the identity matched the expected control.
- Relevant page metadata and crawl timestamp.

When the identity differs from the expected control, archive the response under the **observed** page name and retain the route-to-control mapping as provenance. This keeps experiment variants distinguishable without losing the fact that they were served for a configured route.

If an HTTP 200 HTML response has no valid `data-internal-page-name`, archive it as a **misc** version of the configured page. This is a neutral classification for responses that do not match the expected page format (including pages served during a site migration); it does not assert which technology produced the response. Preserve the raw HTML and diagnostic metadata, leave the observed identity empty, and do not guess a page name from the route or file it as the control page. Responses that are not HTTP 200 remain failures and must not be archived as successful misc pages.

When `archive_misc_assets` is enabled for that registry entry, also capture the page’s directly referenced JavaScript, CSS, and image assets. Discover URLs from HTML script, stylesheet, image, and source elements, including `srcset`, and follow image references in fetched CSS under the same asset-domain allowlist and request bounds. Keep this asset capture separate from identity classification and record whether it was enabled and completed.

## 4. Change detection

### Bundles

Use HTTP validators where available:

1. Send conditional requests with the previously observed ETag or Last-Modified value.
2. Treat a valid `304 Not Modified` as unchanged.
3. When a body is returned, compute a SHA-256 digest and compare it with the prior body digest.
4. Save the validator, digest, response URL, and fetch result in bundle metadata.

An ETag is an HTTP validator, not necessarily a content hash; do not assume every ETag (including those produced by object storage or multipart uploads) is a digest of the body.

Track bundle content by both its declared Roblox bundle name and its content version. If a bundle name is missing, archive it under a stable fallback identifier derived from its URL or content digest, and record that the name was unavailable.

### Pages

Preserve the raw HTML exactly as fetched. For change detection, compute a separate **canonical page digest** from a copy of the HTML using a conservative, documented normalization policy.

The policy should:

- Ignore only known crawl-volatile values, such as the embedded machine ID and its corresponding machine-ID metadata, when they are confirmed to vary without representing a page update.
- Ignore the ordering of script and stylesheet elements while retaining their exact elements and contents in the digest.
- Preserve all other HTML and inline script content by default.
- Record the normalization policy version alongside the digest.
- Never use the normalized representation in place of the raw archived HTML.

This separates machine-specific crawl noise from meaningful changes while keeping the evidence needed to revisit or improve the policy. If the crawler cannot confidently normalize a changing value, prefer reporting a page change over suppressing one.

When the canonical digest and observed page identity match the previous successful crawl under the same archive layout settings, skip the page before asset capture. Do not fetch bundles, write a snapshot or metadata, or advance page state. This intentionally does not detect changed bytes behind unchanged asset references during that crawl. Otherwise, compare the refreshed relevant asset set as a separate signal so page-content, identity, and asset-only updates remain distinguishable.

An optional bundle-links-only change-detection mode compares an order-independent set of filtered, allowed JavaScript and stylesheet bundle URLs. In this mode, ignore all other HTML and identity changes for the skip decision; if links are unchanged, skip before bundle capture. Do not compare this mode against page-content-mode state, or skip when bundle discovery was truncated. This intentionally misses server-rendered page changes and changed bytes behind unchanged URLs.

## 5. Bundle discovery and source maps

For each page:

1. Extract JavaScript bundle URLs and Roblox bundle names from the returned HTML, including `data-bundlename` and `data-bundle-source` where present.
2. Fetch each unique bundle once per page run, subject to the configured asset-domain allowlist and request limits.
3. Scan fetched JavaScript for additional bundle references and source-map references; process discovered assets recursively with cycle detection and a per-run request bound.
4. Associate each bundle with every page and access profile where it was observed.
5. Fetch and parse source maps only where the configured retrieval endpoint is permitted and authorized.
6. Archive each raw source-map response alongside the bundle that references it. Build one comprehensive recovered-source tree per registry page, access profile, and crawl run by combining source files from every permitted source map discovered for that run; retain provenance from each file to all contributing maps and bundles.

For a successful misc page, perform the optional asset capture configured for its registry entry: archive directly referenced JavaScript, CSS, and images, deduplicating URLs and applying the same domain allowlist, response-size, timeout, and per-run limits. Follow image references in fetched CSS only when `archive_misc_assets` is enabled. Asset failures are recorded without discarding the misc page snapshot.

If a source-map request is denied, record the failure and continue the page crawl. Do not transform the request to another host or route it through a proxy to defeat that denial. An alternate endpoint may be configured only after its use is explicitly approved.

The initial implementation should not require a headless browser. Add browser rendering only if test crawls show that required bundles or page content are consistently absent from the returned HTML and cannot be discovered through bounded static scanning.

## 6. Archive layout and retention

Keep raw artifacts immutable by crawl run or content version. A later crawl must not overwrite the only copy of an earlier observation.

The archive root is an ordinary filesystem directory when Git integration is disabled. When Git integration is enabled, the crawler manages it as a Git working tree and stages and commits each successfully completed page/profile run; external automation is not required. If GitHub integration is enabled, the crawler also synchronizes commits with the configured remote. Remote-sync failures are recorded separately and do not invalidate a locally committed archive.

A logical layout is:

- `pages/<observed-page-name>/<access-profile>/...` — raw `page.html`, crawl metadata, and captured page metadata.
- `pages/<snake-case-path-name>/<access-profile>/...` — successful HTTP 200 HTML snapshots with no detected internal page name. The registry key keeps misc snapshots tied to the configured page without inventing an observed identity.
- `bundles/<bundle-name>/<content-version>/...` — raw bundle content, its source-map response files, and bundle metadata, including source, URL, ETag, digest, and associated pages.
- `sources/...` — the comprehensive recovered-source tree assembled from all permitted source maps discovered for that page/profile run, with provenance metadata.
- `misc-assets/<snake-case-path-name>/<access-profile>/...` — optional JavaScript, CSS, and image artifacts captured for misc pages, with URL, digest, content type, and referring page recorded.

Page snapshots should also retain the requested route and registry key, so archive paths based on observed page identity do not erase route context. Sanitize registry, page, bundle, and version names before using them as filesystem paths; keep original values in metadata. In the combined source tree, identical source paths and contents may be stored once with all provenance recorded; conflicting contents for the same source path must remain separately retrievable, with no unrecorded last-write-wins collision.

Metadata may be YAML or JSON, but the schema and schema version should be recorded. At minimum, page crawl metadata should include crawl time, machine ID if observed, requested and final URLs, access profile, registry key, expected and observed page names, identity classification (control, variant, or misc), response status, whether misc asset capture was enabled and completed, page digests, and normalization-policy version. Bundle metadata should include bundle name, URL, source, digest, validator, referring pages, and source-map processing status; for each source map, record its URL, fetch result, validator, and digest.

## 7. Concurrency, retries, and limits

A scheduled job is made up of independent **page × access-profile** runs. Runs may be concurrent, with a configurable global concurrency limit. Within a run, fetching distinct assets may also be concurrent, while duplicate URLs are deduplicated.

Use bounded timeouts, retries with backoff for transient failures, a maximum response size, and per-run limits on discovered assets and recursion depth. Respect rate limits and do not retry permanent authorization or policy denials as though they were transient errors.

An optional committed-memory limit, disabled by default, must bound retained asset response buffers across concurrent page runs. Asset fetches wait for buffer capacity to become available, with cancellation honored; buffers are released after their artifacts are staged. Also apply the configured value as a best-effort Go runtime memory limit. This runtime limit is not a hard process-RSS guarantee, and batch capture must avoid retaining prefetched asset bodies in a way that prevents progress.

Only mark a page/profile run complete after its required artifacts and metadata have been written and, when Git integration is enabled, committed successfully. Partial failures or enabled local Git commit failures should be recorded and should not advance a “last successful” marker. Track optional GitHub synchronization separately.

## 8. Proposed repository architecture

The existing repository is a Go daemon organized into packages for flags, HTTP, cache, HTML parsing, Next.js-specific crawling, source maps, URL handling, alerting, and daemon lifecycle. Its README documents a pipeline that fetches a page, extracts metadata, crawls pages and assets, resolves source maps, writes recovered files, and then alerts or waits for the next pulse. See the [README pipeline and package layout](https://github.com/nikita-petko/next-pages-router-crawler/blob/4ceec460d8d96bee2be8e525db3839eb94321591/README.md#L27-L93) and [project layout](https://github.com/nikita-petko/next-pages-router-crawler/blob/4ceec460d8d96bee2be8e525db3839eb94321591/README.md#L288-L300).

For the Roblox crawler, reuse appropriate infrastructure where practical:

- `flags`, `http`, `cache`, `html`, `sourcemap`, `alerting`, and `daemon` are candidate foundations.
- Add a Roblox-specific crawler package for registry loading, page identity extraction, bundle discovery, and crawl orchestration.
- Add a registry/configuration package or checked-in configuration files for page definitions and expected page names.
- Extend or replace Next.js build-ID tracking with page and bundle validators plus content digests.
- Add archive-writing logic that handles immutable snapshots, metadata schemas, and safe path construction.
- Add optional built-in Git repository management and commit handling, plus optional GitHub remote synchronization; do not require a separate workflow when either is enabled.

This is a proposed mapping to the repository’s documented structure, not a claim that those Roblox-specific components already exist.

## 9. Flow

The existing crawler’s documented flow starts with an initial HTML fetch, extracts Next.js metadata, checks the cached build ID, discovers pages and assets, resolves source maps, writes recovered sources, and then alerts or repeats. The Roblox flow keeps the reusable HTTP, parsing, caching, source-map, alerting, and daemon concepts, but replaces build-manifest discovery with a static registry and per-page change detection.

```text
Scheduler / pulse
       │
       ▼
Load registry entries for this run
       │
       ├── Select one page and one access profile
       ▼
Fetch configured page (bounded, retryable HTTP)
       │
       ├── Failure or denied request → record result; do not mark success
       ▼
Parse raw HTML and page-meta identity
       │
       ├── HTTP 200, missing identity → archive as misc under the registry key
       │                                └── Optionally capture JS/CSS/images
       └── Identity differs from control → classify as observed variant
       ▼
Write raw page and crawl metadata
       │
       ▼
Compute canonical page digest and compare with prior successful snapshot
       │
       ▼
Extract named bundles and allowed asset URLs
       │
       ▼
Fetch unique bundles concurrently, with validators and content digests
       │
       ▼
Scan bundles for bounded, recursive asset and source-map references
       │
       ├── Denied/unapproved source-map endpoint → record and continue
       ▼
Parse permitted source maps and write provenance-linked source tree
       │
       ▼
Prepare final page/profile metadata and change summary
       │
       ▼
If Git is enabled, commit the archive run locally; otherwise skip
       │
       ▼
If GitHub sync is enabled, synchronize with the configured remote; otherwise skip
       ▼
Mark local run complete and record remote-sync status separately
       │
       ├── Optional notification
       └── Next registry entry, or sleep until next daemon interval
```

## 10. Acceptance criteria

A first implementation is ready for scheduled use when:

- A run can target one registry page and one access profile without crawling unlisted routes.
- The observed internal page name is recorded and mismatches are separated from the control archive.
- A successful HTTP 200 HTML response without a detected page name is archived as a misc version, never mislabeled as the control page.
- Misc-page JavaScript, CSS, and image capture is configurable per registry entry, bounded, and recorded in metadata.
- Raw page and bundle artifacts are retained alongside metadata.
- Bundle checks use HTTP validators when available and content digests when bodies are fetched.
- Page change detection excludes only documented volatile values and retains the original HTML.
- Duplicate assets are fetched at most once per run, and recursive discovery is bounded.
- Source-map failures or denials are reported without blocking page archival or being bypassed.
- Git integration is optional; when enabled, completed page/profile archives are committed by the crawler without an external workflow.
- Optional GitHub integration synchronizes with a configured remote using HTTPS username/token or SSH-key authentication.
- Artifact-write or enabled local Git-commit failures do not advance the last successful run state; remote-sync failures are tracked separately.
- Concurrent runs respect configured limits and cannot corrupt the cache or archive.

### Open questions resolved by this proposal

- **How to detect page updates:** retain raw HTML and compare a separately normalized digest that excludes only confirmed crawl-volatile values; also track identity and asset-set changes independently.
- **How to distinguish experiments:** use the observed `data-internal-page-name` as the archive identity, compare it with the configured control name, and preserve the route mapping as provenance.
- **Whether a headless browser is needed:** defer it until static HTML and bounded recursive bundle discovery demonstrably fail to capture required assets.
- **How to handle source-map host differences:** use only an approved, authorized endpoint; do not rewrite or proxy requests to evade a restriction.
- **How to avoid losing history:** store immutable page and bundle versions with metadata and provenance rather than overwriting prior snapshots.# Roblox WWW crawler specification

> **Status:** Proposed design based on the brainstorming notes and the existing `next-pages-router-crawler` repository. The Roblox-specific registry, identity handling, and archive layout described here are new requirements, not features confirmed to exist in the repository.

## 1. Purpose and scope

Build a Go crawler that archives selected Roblox WWW pages, their JavaScript bundles, and source files recovered from source maps. Each crawl run is scoped to **one configured page and one access profile**—authenticated or unauthenticated—so pages can be checked and updated independently.

The crawler should:

- Fetch only pages and assets covered by an explicitly maintained registry and domain allowlist.
- Record which internal page identity the server returned, so experiments and server-driven UI variants are not mistaken for the control page.
- Detect page and bundle changes without relying on a Next.js build ID.
- Preserve crawl metadata and history rather than silently replacing prior observations.
- Optionally use built-in Git integration to commit archive runs and GitHub integration to synchronize them; no external workflow is required for either operation.
- Fetch and archive source maps only from endpoints the crawler is authorized to access. A host rewrite or proxy must not be used to evade an access restriction; if an endpoint denies access, require an approved retrieval method.

Authenticated crawling must use an explicitly authorized account and securely managed credentials. It must not attempt to bypass access controls.

## 2. Crawling configuration

Maintain two related, checked-in configuration sets:

### Page registry

The registry is the authoritative list of pages to crawl. Each entry should include:

- A stable page key.
- The requested URL or route.
- The access profile: authenticated or unauthenticated.
- An optional expected control-page identity.
- Optional request settings needed for a reproducible crawl, such as locale.
- An optional `archive_misc_assets` setting, defaulting to false, to capture assets from successful pages with no detected page identity.
- An enabled/disabled state and an optional note describing the page’s purpose.

The registry should be explicit rather than inferred from a site-wide build manifest. A registry change should be reviewable and should not cause the crawler to discover or crawl arbitrary routes.

### Path-to-page-name map

Map each configured route and access profile to its **expected control-page name**. This is a comparison baseline, not a substitute for the identity observed in the response.

The crawler reads the `page-meta` element’s `data-internal-page-name` value from the HTML head and records it as the observed identity. If it differs from the configured control identity, treat the response as a distinct variant. Do not silently file it as the control page.

### Optional Git and GitHub integration

Git integration is optional. When enabled, the crawler manages the local archive repository and commits completed page/profile runs. GitHub integration is also optional and synchronizes the local repository with a configured GitHub remote; it requires Git integration to be enabled.

GitHub authentication may use an HTTPS username and personal access token (the token is supplied as the password), or an SSH key. Do not use or store an account password. Keep tokens and private keys in a secret store or environment-provided credential mechanism; never place them in checked-in configuration, archive metadata, or logs. Record remote-sync status separately from local archive success so a failed push does not discard a locally committed snapshot.

## 3. Page identity and experiment handling

For every successful page response, record:

- Requested URL and final URL after redirects.
- Access profile and registry key.
- Expected control-page name, if configured.
- Observed `data-internal-page-name`.
- Whether the identity matched the expected control.
- Relevant page metadata and crawl timestamp.

When the identity differs from the expected control, archive the response under the **observed** page name and retain the route-to-control mapping as provenance. This keeps experiment variants distinguishable without losing the fact that they were served for a configured route.

If an HTTP 200 HTML response has no valid `data-internal-page-name`, archive it as a **misc** version of the configured page. This is a neutral classification for responses that do not match the expected page format (including pages served during a site migration); it does not assert which technology produced the response. Preserve the raw HTML and diagnostic metadata, leave the observed identity empty, and do not guess a page name from the route or file it as the control page. Responses that are not HTTP 200 remain failures and must not be archived as successful misc pages.

When `archive_misc_assets` is enabled for that registry entry, also capture the page’s directly referenced JavaScript, CSS, and image assets. Discover URLs from HTML script, stylesheet, image, and source elements, including `srcset`, and follow image references in fetched CSS under the same asset-domain allowlist and request bounds. Keep this asset capture separate from identity classification and record whether it was enabled and completed.

## 4. Change detection

### Bundles

Use HTTP validators where available:

1. Send conditional requests with the previously observed ETag or Last-Modified value.
2. Treat a valid `304 Not Modified` as unchanged.
3. When a body is returned, compute a SHA-256 digest and compare it with the prior body digest.
4. Save the validator, digest, response URL, and fetch result in bundle metadata.

An ETag is an HTTP validator, not necessarily a content hash; do not assume every ETag (including those produced by object storage or multipart uploads) is a digest of the body.

Track bundle content by both its declared Roblox bundle name and its content version. If a bundle name is missing, archive it under a stable fallback identifier derived from its URL or content digest, and record that the name was unavailable.

### Pages

Preserve the raw HTML exactly as fetched. For change detection, compute a separate **canonical page digest** from a copy of the HTML using a conservative, documented normalization policy.

The policy should:

- Ignore only known crawl-volatile values, such as the embedded machine ID and its corresponding machine-ID metadata, when they are confirmed to vary without representing a page update.
- Ignore the ordering of script and stylesheet elements while retaining their exact elements and contents in the digest.
- Preserve all other HTML and inline script content by default.
- Record the normalization policy version alongside the digest.
- Never use the normalized representation in place of the raw archived HTML.

This separates machine-specific crawl noise from meaningful changes while keeping the evidence needed to revisit or improve the policy. If the crawler cannot confidently normalize a changing value, prefer reporting a page change over suppressing one.

When the canonical digest and observed page identity match the previous successful crawl under the same archive layout settings, skip the page before asset capture. Do not fetch bundles, write a snapshot or metadata, or advance page state. This intentionally does not detect changed bytes behind unchanged asset references during that crawl. Otherwise, compare the refreshed relevant asset set as a separate signal so page-content, identity, and asset-only updates remain distinguishable.

An optional bundle-links-only change-detection mode compares an order-independent set of filtered, allowed JavaScript and stylesheet bundle URLs. In this mode, ignore all other HTML and identity changes for the skip decision; if links are unchanged, skip before bundle capture. Do not compare this mode against page-content-mode state, or skip when bundle discovery was truncated. This intentionally misses server-rendered page changes and changed bytes behind unchanged URLs.

## 5. Bundle discovery and source maps

For each page:

1. Extract JavaScript bundle URLs and Roblox bundle names from the returned HTML, including `data-bundlename` and `data-bundle-source` where present.
2. Fetch each unique bundle once per page run, subject to the configured asset-domain allowlist and request limits.
3. Scan fetched JavaScript for additional bundle references and source-map references; process discovered assets recursively with cycle detection and a per-run request bound.
4. Associate each bundle with every page and access profile where it was observed.
5. Fetch and parse source maps only where the configured retrieval endpoint is permitted and authorized.
6. Archive each raw source-map response alongside the bundle that references it. Build one comprehensive recovered-source tree per registry page, access profile, and crawl run by combining source files from every permitted source map discovered for that run; retain provenance from each file to all contributing maps and bundles.

For a successful misc page, perform the optional asset capture configured for its registry entry: archive directly referenced JavaScript, CSS, and images, deduplicating URLs and applying the same domain allowlist, response-size, timeout, and per-run limits. Follow image references in fetched CSS only when `archive_misc_assets` is enabled. Asset failures are recorded without discarding the misc page snapshot.

If a source-map request is denied, record the failure and continue the page crawl. Do not transform the request to another host or route it through a proxy to defeat that denial. An alternate endpoint may be configured only after its use is explicitly approved.

The initial implementation should not require a headless browser. Add browser rendering only if test crawls show that required bundles or page content are consistently absent from the returned HTML and cannot be discovered through bounded static scanning.

## 6. Archive layout and retention

Keep raw artifacts immutable by crawl run or content version. A later crawl must not overwrite the only copy of an earlier observation.

The archive root is an ordinary filesystem directory when Git integration is disabled. When Git integration is enabled, the crawler manages it as a Git working tree and stages and commits each successfully completed page/profile run; external automation is not required. If GitHub integration is enabled, the crawler also synchronizes commits with the configured remote. Remote-sync failures are recorded separately and do not invalidate a locally committed archive.

A logical layout is:

- `pages/<registry-key>/<access-profile>/<observed-page-name>/<crawl-run>/...` — raw `page.html`, crawl metadata, and captured page metadata.
- `pages/<registry-key>/<access-profile>/misc/<crawl-run>/...` — successful HTTP 200 HTML snapshots with no detected internal page name. The registry key keeps misc snapshots tied to the configured page without inventing an observed identity.
- `bundles/<bundle-name>/<access-profile>/<content-version>/...` — raw bundle content, its source-map response files, and bundle metadata, including source, URL, ETag, digest, and associated pages.
- `sources/<registry-key>/<access-profile>/<crawl-run>/...` — the comprehensive recovered-source tree assembled from all permitted source maps discovered for that page/profile run, with provenance metadata.
- `assets/<registry-key>/<access-profile>/misc/<crawl-run>/...` — optional JavaScript, CSS, and image artifacts captured for misc pages, with URL, digest, content type, and referring page recorded.

Page snapshots should also retain the requested route and registry key, so archive paths based on observed page identity do not erase route context. Sanitize registry, page, bundle, and version names before using them as filesystem paths; keep original values in metadata. In the combined source tree, identical source paths and contents may be stored once with all provenance recorded; conflicting contents for the same source path must remain separately retrievable, with no unrecorded last-write-wins collision.

Metadata may be YAML or JSON, but the schema and schema version should be recorded. At minimum, page crawl metadata should include crawl time, machine ID if observed, requested and final URLs, access profile, registry key, expected and observed page names, identity classification (control, variant, or misc), response status, whether misc asset capture was enabled and completed, page digests, and normalization-policy version. Bundle metadata should include bundle name, URL, source, digest, validator, referring pages, and source-map processing status; for each source map, record its URL, fetch result, validator, and digest.

## 7. Concurrency, retries, and limits

A scheduled job is made up of independent **page × access-profile** runs. Runs may be concurrent, with a configurable global concurrency limit. Within a run, fetching distinct assets may also be concurrent, while duplicate URLs are deduplicated.

Use bounded timeouts, retries with backoff for transient failures, a maximum response size, and per-run limits on discovered assets and recursion depth. Respect rate limits and do not retry permanent authorization or policy denials as though they were transient errors.

Only mark a page/profile run complete after its required artifacts and metadata have been written and, when Git integration is enabled, committed successfully. Partial failures or enabled local Git commit failures should be recorded and should not advance a “last successful” marker. Track optional GitHub synchronization separately.

## 8. Proposed repository architecture

The existing repository is a Go daemon organized into packages for flags, HTTP, cache, HTML parsing, Next.js-specific crawling, source maps, URL handling, alerting, and daemon lifecycle. Its README documents a pipeline that fetches a page, extracts metadata, crawls pages and assets, resolves source maps, writes recovered files, and then alerts or waits for the next pulse. See the [README pipeline and package layout](https://github.com/nikita-petko/next-pages-router-crawler/blob/4ceec460d8d96bee2be8e525db3839eb94321591/README.md#L27-L93) and [project layout](https://github.com/nikita-petko/next-pages-router-crawler/blob/4ceec460d8d96bee2be8e525db3839eb94321591/README.md#L288-L300).

For the Roblox crawler, reuse appropriate infrastructure where practical:

- `flags`, `http`, `cache`, `html`, `sourcemap`, `alerting`, and `daemon` are candidate foundations.
- Add a Roblox-specific crawler package for registry loading, page identity extraction, bundle discovery, and crawl orchestration.
- Add a registry/configuration package or checked-in configuration files for page definitions and expected page names.
- Extend or replace Next.js build-ID tracking with page and bundle validators plus content digests.
- Add archive-writing logic that handles immutable snapshots, metadata schemas, and safe path construction.
- Add optional built-in Git repository management and commit handling, plus optional GitHub remote synchronization; do not require a separate workflow when either is enabled.

This is a proposed mapping to the repository’s documented structure, not a claim that those Roblox-specific components already exist.

## 9. Flow

The existing crawler’s documented flow starts with an initial HTML fetch, extracts Next.js metadata, checks the cached build ID, discovers pages and assets, resolves source maps, writes recovered sources, and then alerts or repeats. The Roblox flow keeps the reusable HTTP, parsing, caching, source-map, alerting, and daemon concepts, but replaces build-manifest discovery with a static registry and per-page change detection.

```text
Scheduler / pulse
       │
       ▼
Load registry entries for this run
       │
       ├── Select one page and one access profile
       ▼
Fetch configured page (bounded, retryable HTTP)
       │
       ├── Failure or denied request → record result; do not mark success
       ▼
Parse raw HTML and page-meta identity
       │
       ├── HTTP 200, missing identity → archive as misc under the registry key
       │                                └── Optionally capture JS/CSS/images
       └── Identity differs from control → classify as observed variant
       ▼
Write raw page and crawl metadata
       │
       ▼
Compute canonical page digest and compare with prior successful snapshot
       │
       ▼
Extract named bundles and allowed asset URLs
       │
       ▼
Fetch unique bundles concurrently, with validators and content digests
       │
       ▼
Scan bundles for bounded, recursive asset and source-map references
       │
       ├── Denied/unapproved source-map endpoint → record and continue
       ▼
Parse permitted source maps and write provenance-linked source tree
       │
       ▼
Prepare final page/profile metadata and change summary
       │
       ▼
If Git is enabled, commit the archive run locally; otherwise skip
       │
       ▼
If GitHub sync is enabled, synchronize with the configured remote; otherwise skip
       ▼
Mark local run complete and record remote-sync status separately
       │
       ├── Optional notification
       └── Next registry entry, or sleep until next daemon interval
```

## 10. Acceptance criteria

A first implementation is ready for scheduled use when:

- A run can target one registry page and one access profile without crawling unlisted routes.
- The observed internal page name is recorded and mismatches are separated from the control archive.
- A successful HTTP 200 HTML response without a detected page name is archived as a misc version, never mislabeled as the control page.
- Misc-page JavaScript, CSS, and image capture is configurable per registry entry, bounded, and recorded in metadata.
- Raw page and bundle artifacts are retained alongside metadata.
- Bundle checks use HTTP validators when available and content digests when bodies are fetched.
- Page change detection excludes only documented volatile values and retains the original HTML.
- Duplicate assets are fetched at most once per run, and recursive discovery is bounded.
- Source-map failures or denials are reported without blocking page archival or being bypassed.
- Git integration is optional; when enabled, completed page/profile archives are committed by the crawler without an external workflow.
- Optional GitHub integration synchronizes with a configured remote using HTTPS username/token or SSH-key authentication.
- Artifact-write or enabled local Git-commit failures do not advance the last successful run state; remote-sync failures are tracked separately.
- Concurrent runs respect configured limits and cannot corrupt the cache or archive.

### Open questions resolved by this proposal

- **How to detect page updates:** retain raw HTML and compare a separately normalized digest that excludes only confirmed crawl-volatile values; also track identity and asset-set changes independently.
- **How to distinguish experiments:** use the observed `data-internal-page-name` as the archive identity, compare it with the configured control name, and preserve the route mapping as provenance.
- **Whether a headless browser is needed:** defer it until static HTML and bounded recursive bundle discovery demonstrably fail to capture required assets.
- **How to handle source-map host differences:** use only an approved, authorized endpoint; do not rewrite or proxy requests to evade a restriction.
- **How to avoid losing history:** store immutable page and bundle versions with metadata and provenance rather than overwriting prior snapshots.
