# Implementation status

| Area | Available now | Remaining design items |
| --- | --- | --- |
| Engine and queue | Middleware, concurrency limits, exact deduplication, a persistent queue ordered by depth, cancellation, and resume | Bloom filter, freshness-based scoring, and a Redis backend |
| HTTP fetching | Timeouts, response size limits, redirect checks, ETag and Last-Modified validation, and scope checks by origin and path | Client certificates and login sessions with MFA |
| Extraction | CSS, XPath, regular expressions, JSONPath, JSON-LD, typed fields, RSS and Atom feeds, sitemaps, and link-based pagination | Provider-specific cursors and address normalization |
| Storage and delivery | SQLite, PostgreSQL, compressed archives, JSONL and Parquet export, S3 and GCS publishing, and change events for Kafka and webhooks | Retention policies and deletion by data subject |
| Spider authoring | Chat providers, bounded sampling, selector proposals, validation, bounded repair attempts, operator approval, fixtures, and standalone binaries | A maintenance assistant that proposes patches when the DOM changes |
| Browser rendering | Chromium with supervised resource loading, selector waits, a shared request budget, isolated contexts in one browser process, DOM snapshots, and PNG screenshots | Application-specific waits for pages with persistent connections |
| Scaling and telemetry | PostgreSQL workers coordinated by origin, adaptive limits, a persistent audit trail, Prometheus metrics, and OTLP traces | Managed dashboards and alerts |
| Protection and access | Passive detection from response evidence, access checks before extraction and archiving, API authorization for exact endpoints, and provenance for each record | Confidence calibration using historical observations for each provider |
| Coverage and egress | Reports on visited URLs, HTTP/HTTPS/SOCKS proxies, fixed routes per origin, and request accounting | Active infrastructure discovery and IP rotation to increase quotas are outside the scope of this implementation |
