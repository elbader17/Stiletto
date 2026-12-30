# Implementation roadmap

The milestones below describe capabilities in the 1.0 codebase. The spider format remains `version: 1`. See the [catalog workflow](catalog-workflow.md) for configuration and migration notes.

| Milestone | Delivered | Verification |
| --- | --- | --- |
| 0.2 | Distinct withdrawals, unverified rows, protected output, deterministic source precedence | [Catalog refresh tests](../internal/core/catalog_test.go) |
| 0.3 | Catalog quality gates, metadata, ordered selectors and entity binding | [Selector tests](../internal/extract/selectors_test.go) |
| 0.4 | Public reference discovery, field evidence and scheduled refresh | [CLI workflows](../internal/cli/workflow_test.go) |
| 0.5 | Bounded image downloads, content hashes, thumbnails and offline bundles | [Image bundle tests](../internal/cli/workflow_test.go) |
| 0.6 | Report views for records, coverage, gallery, changes and sources | [CSV and HTML tests](../internal/csvreport/files_test.go) |
| 0.7 | Local diagnosis, fixture checks and optional model-assisted suggestions | [Proposal tests](../internal/cli/workflow_test.go) |
| 1.0 | Schema, CLI, Go API, examples and compatibility checks | [CI workflow](../.github/workflows/ci.yml) and [standalone recovery](../scripts/smoke.py) |
| Current | JSON Lines, published JSON pagination, local fixture suites and record queries | [Live and replay checks](../scripts/tools_smoke.py) and [regression tests](../internal/workbench/suite_test.go) |
| Current | Discoverable JSON and MCP tools for local samples and an optional read-only catalog | [Tool contracts](../internal/cli/tools_test.go) and [protocol tests](../internal/toolbox/mcp_test.go) |

## Other design items

These longer-term options are separate from the 1.0 milestones.

| Area | Available now | Remaining design items |
| --- | --- | --- |
| Engine and queue | Middleware, concurrency limits, exact deduplication, a persistent queue ordered by depth, cancellation, and resume | Bloom filter, freshness-based scoring, and a Redis backend |
| HTTP fetching | Timeouts, response size limits, redirect checks, ETag and Last-Modified validation, and scope checks by origin and path | Client certificates and login sessions with MFA |
| Extraction | CSS, XPath, regular expressions, JSONPath, JSON-LD, CSV, JSON Lines, typed fields, RSS and Atom feeds, sitemaps, and published HTML and JSON pagination links | Provider-specific cursors and address normalization |
| Storage and delivery | SQLite, PostgreSQL, compressed archives, JSONL and Parquet export, S3 and GCS publishing, and change events for Kafka and webhooks | Retention policies and deletion by data subject |
| Spider authoring | Chat providers, bounded sampling, selector proposals, validation, bounded repair attempts, operator approval, fixtures, standalone binaries and tested selector suggestions | Multi-fixture review across independent checkpoints |
| Browser rendering | Chromium with supervised resource loading, selector waits, a shared request budget, isolated contexts in one browser process, DOM snapshots, and PNG screenshots | Application-specific waits for pages with persistent connections |
| Scaling and telemetry | PostgreSQL workers coordinated by origin, adaptive limits, a persistent audit trail, Prometheus metrics, and OTLP traces | Managed dashboards and alerts |
| Protection and access | Passive detection from response evidence, access checks before extraction and archiving, API authorization for exact endpoints, and provenance for each record | Confidence calibration using historical observations for each provider |
| Coverage and egress | Reports on visited URLs, HTTP/HTTPS/SOCKS proxies, fixed routes per origin, and request accounting | Active infrastructure discovery and IP rotation to increase quotas are outside the scope of this implementation |
