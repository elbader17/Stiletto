# Reliable catalog extraction

The [verified spider](../examples/verified.yaml) runs against the local server from the [quick start](../README.md#run-the-local-example). All features below work in the Go CLI. Only the optional proposal service needs a model.

## Discover published sources

```sh
export STILETTO_CONTACT=operator@example.invalid
bin/stiletto discover http://127.0.0.1:8080/catalog.html --out .stiletto/discovery
bin/stiletto discover https://example.invalid/catalog --fixture testdata/site/catalog.html
```

A live inspection checks the seed through the crawl gateway. Use a final, public document URL. A redirect requires choosing its destination explicitly. A local fixture makes no requests. Supply a real operator contact for live sites.

Discovery lists up to 500 references from the document and the already retrieved robots policy. It recognizes sitemaps, RSS, Atom, structured metadata, links to published CSV, JSON, JSON Lines and XML files, and links declaring API documentation. It respects content and link directives. A reference identifies a candidate for review. The command makes no requests to those candidates and grants them no additional scope.

Standard output contains JSON. Its `spec` field contains the same reusable YAML as `spider.yaml`. A new `--out` directory also receives `sources.csv` and `sources.html`. Inspect field names, row selectors, identities and scope before accepting a proposal. Use `preview` on a saved fixture. Add reviewed data links under `cdn_sources` as described in the [scraping guide](scraping-techniques.md).

### Review an inferred listing

For HTML catalogs, `discover` compares article, list and product containers, checking their headings, links, images and prices. It favors full titles in heading link attributes. It can propose availability, product URLs and prices when the sample supports them. A product URL becomes the record key only when all sample rows have distinct normalized links. Prices that fail currency conversion stay as text. Common next links are considered only when they are unambiguous, in scope and eligible for traversal.

The command tests the proposed selectors against the single response in memory. `sample_records` gives the number of rows matched in this sample. It excludes later pages. Review the result before crawling. A small count can indicate a layout the heuristics did not recognize. No image download is enabled automatically.

For JSON and JSON Lines, discovery looks for scalar fields in the first 100 rows. It can infer numeric and boolean types and keeps identifiers as strings. CSV columns start as text. With two or more extracted records, a complete, unique `id`, `sku`, `isbn`, `gtin` or `uuid` can become the proposed key. Verify uniqueness across pages. For JSON, review any proposed `json_next` against the publisher's documentation.

### Test a revision on saved pages

`verify` checks each page, resolves the winning record for each key and evaluates quality thresholds. A suite can include a prior row count for the drop check. `compare` runs both spiders on the same pages. A change of selector that preserves a value leaves the record unchanged.

```sh
bin/stiletto verify examples/verified.yaml testdata/site/books.suite.json
bin/stiletto compare examples/catalog.yaml examples/verified.yaml testdata/site/books.suite.json
```

If `extraction_ok` is false, the page cannot establish that a record has disappeared. A mismatched expected value on a usable page still yields a comparison. For an assistant, pass `diagnose.candidate` to `compare` and include samples with both old and new markup. See [the tool index](../llms.txt).

## Understand crawl policy diagnostics

`discover` reports a failed policy check directly in the error message. `run` and `diagnose` include `robots_issues` for unresolved checks in the current traversal. `coverage` includes the affected target, reason and guidance under `robots_issue`. The per-target HTTP status is zero when the page was never requested. An HTTP response from the policy endpoint is identified separately by `http_status`. The audit stream keeps each attempt, including transient failures that recovered.

| Kind | Meaning |
| --- | --- |
| `disallowed` | The site's rules exclude the requested path. Respect the published policy. |
| `dns`, `tls`, `timeout`, `http2`, `transport` | A network problem prevented a usable response. Review the reported route or service before retrying. |
| `http`, `rate_limit`, `access_block` | The policy request encountered an unexpected status, rate limit or access restriction. |
| `unusable_response`, `content_type`, `parse`, `invalid_validator`, `redirect` | The response could not be accepted as a valid public policy. |
| `budget`, `size_limit` | A configured resource limit stopped the policy check. |

When an unresolved check prevents collection, Stiletto leaves the target untouched. The configured retries and existing origin stops still apply. `diagnose` can report network or image evidence even when no public page body is archived. In this case the selector diagnosis reports `unavailable` and accepts a local `--fixture` for further testing.

## Resolve a field and preserve its evidence

```yaml
fields:
  sku: {css: '[data-sku]', attr: data-sku, required: true}
  title:
    required: true
    sources:
      - jsonld: $.name
      - css: h1.product-title
      - meta: og:title
  price:
    type: currency
    sources:
      - jsonld: $.offers.price
      - css: .price
  image_url:
    type: url
    sources:
      - jsonld: $.image
      - css: img[srcset]
        attr: srcset
      - meta: og:image
      - css: img[src]
        attr: src
key: [sku]
```

Each source has one selector. The outer field defines type and requiredness. A missing, blank or unconvertible value advances to the next source. A conversion error with no valid fallback fails the row. A missing optional field is omitted. Missing identity fields always fail extraction.

All JSON-LD fields for one row resolve against one entity. A visible SKU or another supported product identifier can select among products. Otherwise Stiletto prefers the first matching object that supplies a required field or key. Use `items` to scope repeated products to their own containers. For arrays of public JSON records, use `json_items`. CSS `attr: srcset` chooses the largest numeric descriptor from a conventional width or density list. Use `type: urls` for a JSON array of URLs or image objects with `url` or `contentUrl`.

JSONL and Parquet include the winning selector, attribute and observation time under `provenance`. The enclosing record supplies the origin URL, body hash and network route. Hover over a cell in a snapshot viewer for its field evidence. Local fixture extraction omits live timestamps, keeping fixture comparisons reproducible. The change fingerprint covers normalized fields only.

When several pages provide one key, Stiletto keeps a complete winning record. Declared entry points take precedence in traversal order, including the order within `cdn_sources`. Other URLs use lexical order. Review `duplicate_keys` and `conflicting_keys` in the summary. To keep two independent offers, include an offer or seller identifier in `key`. Use `quality.unique_keys` to reject cross-source duplicates entirely.

## Protect the published snapshot

```yaml
quality:
  min_records: 20
  max_drop_percent: 30
  unique_keys: true
  required_coverage:
    title: 100
    price: 90
    image_url: 75
  empty_selector: .catalog-is-empty
  on_failure: quarantine
```

The engine checkpoints candidates and links in a transaction. Keyed spiders and spiders with quality rules reconcile the candidates after the queue drains. The coverage denominator is the number of distinct winning records. The drop threshold compares that count with the previous published snapshot for the same spec. A value exactly on a threshold passes.

A duplicate within one page or an unexplained empty result invalidates that page. A navigation page with followable children can yield no records. To confirm an empty catalog, declare a publisher-provided `empty_selector` or explicitly use `allow_empty: true`. Aggregate thresholds still apply.

A rejected catalog reports `quality.quarantined` and `quality.issues`. Inspect permitted archived pages with `diagnose` or `replay`. Replay shows raw per-page observations, including conflicts. Export reads the reconciled snapshot. After resolving the issue, run `--fresh`. A partial or blocked run leaves existing files untouched. Review earlier copies separately when a publisher changes its access conditions.

| State | Meaning |
| --- | --- |
| `verified` | The winning source supplied the record. |
| `unverified` | A temporary failure, rate limit or invalid extraction prevented confirmation. |
| `stale` | The previous source was absent from the new traversal. |
| `withdrawn` | Policy or access restrictions removed the source from the current snapshot. A separate withdrawal event records this decision. |
| `deleted` | A valid observation of the source confirmed that the key disappeared. |

Run `coverage` to see the latest response and crawl outcome, `scope` for access decisions and `diff` for the complete change history. Notifications use confirmed change events. Withdrawals are separately visible in `diff` and incremental exports.

## Refresh a catalog

```yaml
freshness:
  catalog: 24h
  prices: 6h
  descriptions: 7d
  images: 30d
```

A normal exclusive `run` requeues due pages when resuming a drained queue. Invoke it periodically with your scheduler. This setting does not start a background daemon. A document has one HTTP response, so the shortest applicable interval wins. `catalog` is the page interval, `prices` applies to `price`, `descriptions` to `description`, and a field name can also carry an interval. `images` controls the independent asset cache. Durations support Go units and whole days. Existing validators, origin budgets and stop decisions remain in force.

```sh
bin/stiletto run examples/verified.yaml --fresh
bin/stiletto export examples/verified.yaml --changes-only
bin/stiletto export examples/verified.yaml --changes-only --output exports/books/delta.csv
```

A traversal starts at the first crawl, an explicit refresh or a due refresh. Resuming interrupted work keeps the same boundary. Incremental export emits the latest event per key in that traversal, including tombstones for deleted and withdrawn keys. JSONL and Parquet carry a `change` field. CSV adds `_change` and `_key`, prefixing extra underscores on collision. Repeated exports are read-only and do not consume events.

## Build an offline photo bundle

```yaml
assets:
  images:
    enabled: true
    download: true
    fields: [image_url]
    directory: images
    deduplicate: true
    max_size: 5MB
    limit: 1000
    formats: [jpeg, png, webp]
    generate_thumbnails: true
```

A successful exclusive crawl can fetch images from verified public records. If `fields` is absent, common image field names are detected. The image URL must fall within the spider's existing scope. Declare any permitted image host and path alongside the page origin in `scope`. Requests use the crawl gateway with robots checks, delays, egress limits and anti-bot stops. Images that redirect, negotiate cookies, forbid storage or fail validation are skipped. Images do not receive API credentials.

The smaller of `limits.bytes` and `max_size` bounds each download. Images must match their declared media type, fully decode and fit within 24 megapixels. The default limit is 1,000 distinct URLs per collection. A SHA-256 digest identifies each stored image. Deduplication shares identical files across records. Each manifest entry retains its own record key and source URL.

```sh
bin/stiletto run examples/verified.yaml --output exports/books/catalog.csv
bin/stiletto export examples/verified.yaml --output exports/books/catalog.csv
```

The first command collects eligible photos. The second uses only local state. With downloads enabled, the export includes `catalog.csv`, `catalog.html`, `catalog.json` and `catalog.manifest.json`. Image directories appear when photos are available. Keep the files together when moving the report. The offline viewer uses local files for previews, including thumbnails when requested. Missing downloads stay blank. `view FILE.csv` can regenerate a basic report from a CSV alone. To retain crawl evidence, regenerate the report from the checkpoint.

### Read the image counts

The `images` object in the run summary counts distinct normalized image URLs from verified public records. The latest collection also appears in `diagnose`, `collection` in the image manifest and the HTML overview. These totals refer to the collection as a whole, including when an incremental export shows fewer rows.

| Field | Meaning |
| --- | --- |
| `found` | Distinct URLs found in configured image fields, including restricted URLs. |
| `downloaded` | URLs successfully retrieved, validated and stored during this collection. |
| `cached` | URLs served from the permitted image cache. |
| `restricted` | URLs excluded by scope, robots rules, access decisions, storage directives or origin stops. |
| `failed` | Failed requests, unusable policy responses and invalid image data. |
| `limited` | URLs beyond the configured collection limit. |
| `skipped` | Total restricted, failed and limited URLs. |
| `reasons` | Counts for each specific reason, such as `Cache-Control: no-store`. |

`found` equals `downloaded + cached + skipped`. A single file can represent several URLs after deduplication. Field coverage measures extracted values, so a catalog can have complete image URL coverage and zero downloadable images. The HTML overview measures local photos in an offline bundle. Open Sources or run `coverage` to see each URL's outcome. An HTTP 200 response can still prohibit storage.

## Diagnose changes before adopting a new spider

```sh
bin/stiletto diagnose examples/verified.yaml
bin/stiletto diagnose examples/catalog.yaml --fixture testdata/site/catalog.html
bin/stiletto diagnose examples/verified.yaml --suggest .stiletto/candidate.yaml
```

The diagnostic reads in-scope archived pages or a local fixture. It measures field coverage and reports validation errors. A relaxed second pass helps isolate a missing required selector. Scope and archive restrictions still apply. The diagnostic has a 128 MiB archive budget. A fixture can isolate a smaller sample.

Local suggestions use visible element names, classes and microdata. Proposed selectors are tested on the samples. When a candidate passes checks without lowering row count or coverage, `--suggest` writes a **new** YAML file. A healthy spider with no suggestions produces no file. Review model identity and exact field meanings before adopting changes. The existing spider and checkpoint remain untouched.

Only `diagnose --ai` sends a bounded sample outline, selectors and coverage to the configured model. Configure the same `STILETTO_MODEL_URL`, `STILETTO_MODEL` and optional key as for `new`. Use an approved provider for the data. The model can propose a row selector and replacements for existing fields. Types, requiredness, identity keys, network scope and credentials remain operator-controlled. Running the resulting spider needs no model.

## Upgrade notes

The spider format remains version 1. Existing single-selector spiders retain their configuration hash. New state tables are created on writer open. Run an explicit fresh crawl to populate evidence and candidates for older checkpoints. A changed spec still requires a new checkpoint or explicit `--fresh`, which replaces the old records for that spider. Use a separate state path when comparing two specifications.

Spiders with an explicit key or quality rules publish when the frontier drains. `records_written` counts page observations. The quality summary counts distinct candidates. Shared PostgreSQL workers can contribute observations. Use an exclusive runner for scheduled refreshes and photo collection. HTML and local bundle generation, catalog reconciliation and diagnostics require memory proportional to their inputs.
