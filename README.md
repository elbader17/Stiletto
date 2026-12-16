# Stiletto

<p align="center">
  <img src="./stiletto-logo.jpeg" alt="Stiletto logo" width="560">
</p>

Stiletto is a Go framework for extracting data from web pages and APIs with declarative spiders. The CLI follows links within the spider's scope and enforces each origin's crawl rules. It checkpoints observations, newly discovered URLs, and crawl progress together. Keyed catalogs resolve conflicts before publishing a snapshot. Each record includes its source URL, spider name, access classification, network route, and content hash.

For worked examples of how to read a catalog from a CDN, select records from HTML or JSON, follow a feed, and match product photos to exact models, see the [guide to scraping techniques](docs/scraping-techniques.md).

The [catalog workflow](docs/catalog-workflow.md) covers source discovery, quality gates, field provenance, image bundles, incremental updates, and offline diagnostics. The [implementation roadmap](docs/roadmap.md) links each milestone to its tests.

## Run the local example

Build on Linux with Go 1.23 or later. Python 3 serves the example site. Spiders that render JavaScript also need Chromium.

```sh
make build
bin/stiletto validate examples/catalog.yaml
bin/stiletto dry-run examples/catalog.yaml testdata/site/catalog.html
```

To try pagination, auditing, and checkpoint recovery, start the example site in one terminal.

```sh
python3 -m http.server 8080 --bind 127.0.0.1 --directory testdata/site
```

In another terminal, run the catalog spider twice and replay its archive.

```sh
bin/stiletto run examples/catalog.yaml --output .stiletto/books.jsonl
bin/stiletto run examples/catalog.yaml
bin/stiletto replay examples/catalog.yaml
```

The first run writes two books. The second reports `pages_processed: 0` because both pages are already in the checkpoint. The `replay` command applies the selectors to the locally archived pages. To check the site for changes, use `run` with `--fresh`. The other examples read an RSS feed and a JSON API from the same server.

### Try a verified catalog

With the example server running, use the [verified example](examples/verified.yaml) to explore quality checks and offline reporting. The sample books have no photos. The gallery populates when a source supplies image URLs.

```sh
bin/stiletto discover http://127.0.0.1:8080/catalog.html --contact operator@example.invalid --out .stiletto/discovery
bin/stiletto run examples/verified.yaml --output exports/books/catalog.csv
bin/stiletto diagnose examples/verified.yaml
bin/stiletto export examples/verified.yaml --changes-only --output exports/books/changes.csv
```

For HTML listings, `discover` tests repeated cards and common pagination links. Check `sample_records` and review the generated YAML before crawling. When image collection is enabled, `run` and `diagnose` distinguish URLs found, files downloaded, cache hits and restrictions. The HTML overview includes a breakdown by reason.

If Stiletto cannot establish crawl rules, `robots_issues` identifies the policy URL, failure class, attempt count and recommended action. Use `coverage` for individual decisions and `audit` to inspect each attempt. [Diagnostic fields and examples](docs/catalog-workflow.md#understand-crawl-policy-diagnostics)

Open `exports/books/catalog.html` to inspect the records, field coverage, image gallery, change history, and access decisions. Output paths from `run` are replaced only after a successful crawl. A failed quality check leaves the last published snapshot available for review. Access withdrawals take effect immediately.

## Browse a CSV export

Give the output a `.csv` extension to write a CSV and an HTML viewer together. This command reads the saved checkpoint and creates `exports/books.csv` and `exports/books.html`.

```sh
bin/stiletto export examples/catalog.yaml --output exports/books.csv
```

Open `books.html` directly in a browser. The HTML embeds the data, styles, and Stiletto logo. Keep the CSV beside it for **Download CSV**, which always downloads the complete file in its original order.

- Press `/` to search every field, including hidden columns. Use **Filters** to search a specific field or narrow the results to records with photos, changes, or review flags when available.
- On desktop, **Columns** controls which fields appear in the table. Exports with more than nine fields initially show seven. Click a column heading to sort ascending, descending, then return to CSV order. Phones show a compact list with a separate **Sort** control.
- Open a record to inspect or copy any original value. **Field source** shows the selector and observation time when the checkpoint includes that evidence.
- Select a thumbnail to enlarge it. Use the left and right arrow keys to browse images or records and `Esc` to close the current view.

To create both files at the end of a crawl, pass the same `--output exports/books.csv` to `stiletto run` or to a standalone spider. Use `bin/stiletto view exports/books.csv` to generate a viewer from a CSV alone. Use `export` with the original checkpoint to keep field sources, change history, and crawl diagnostics.

To show photos, include an image field in your spider, for example `image_url: {css: 'img.cover', attr: src, type: url}` under `fields`. The viewer shows a clickable thumbnail for image URLs and supports galleries in an `images` column containing a JSON array of URLs. Remote photos load from their original host. For an offline export, keep the images alongside the CSV and use paths such as `./images/cover.jpg`.

## Write a spider

```yaml
version: 1
name: catalog
contact: operator@example.invalid
seeds: [http://127.0.0.1:8080/catalog.html]
items: 'article[itemtype="Book"]'
fields:
  isbn: {css: '[data-isbn]', attr: data-isbn, required: true}
  title: {css: h2, required: true}
  price: {xpath: './/span[@class="price"]', type: currency}
key: [isbn]
follow: 'a[rel="next"]'
limits: {pages: 100, depth: 2, workers: 4, delay: 1s, timeout: 20s}
```

Supply an operator contact that the site owner can reach. You can set it at runtime with `STILETTO_CONTACT`. The `pages` limit counts queue entries processed per invocation, including redirect hops and skipped entries. The `workers` limit controls how many origins can run concurrently. Each origin handles one request at a time and shares its budget across `robots.txt`, pages, browser resources, and image downloads.

The optional `hosts` map configures each origin's minimum `delay`, the fraction of its advertised rate limit to use (`margin`, default 0.8), and minimum delays for path prefixes (`path_delays`). The engine honors `Crawl-delay`, `Retry-After`, and advertised quota windows.

Each field takes CSS, XPath, JSONPath, JSON-LD, metadata (`meta`), a regular expression, or an ordered `sources` list. Use `attr` to extract an attribute and `json_items` to select rows from a JSON response. Field types are `string`, `int`, `number`, `currency`, `date`, `bool`, `url`, and `urls`. If a required field is missing, the engine records an error in the page's audit trail. A stable key such as an ISBN lets you track the same record across runs. The default key uses the page URL and row position.

A spider can start from `seeds`, `feeds`, or `sitemaps`. Their exact origins define the default scope. Use `scope` to restrict path prefixes per origin. The engine normalizes and deduplicates links and checks redirect destinations. YAML and TOML accept the same fields. The CLI validates relationships between fields and compiles selectors. Editors can use the [spider schema](schema/spider.json).

When a publisher provides a paged feed, put its URL in `feeds`. Stiletto follows feed-level `rel="next"` links in Atom and `atom:link rel="next"` in an RSS channel. Relative links honor `xml:base`. Feed pages and entries share the spider's scope, depth limit, request budget, and robots checks. [Feed paging standard](https://www.rfc-editor.org/rfc/rfc5005.html#section-3)

### Read a catalog from a CDN

Declare a publisher's CDN URL under `cdn_sources` to start directly from a data file. A CDN-only spider can run with the following specification.

```yaml
version: 1
name: publisher-catalog
contact: operator@example.invalid
cdn_sources:
  - url: https://cdn.example.org/publisher/catalog.csv
    format: csv
fields:
  sku: {jsonpath: '$.sku', required: true}
  price: {jsonpath: '$.price', type: number}
  image_url: {jsonpath: '$.image', type: url}
key: [sku]
```

| Format | Published content | How Stiletto reads it |
| --- | --- | --- |
| `csv` | UTF-8 `text/csv` with a header | Each row is an object keyed by column name. JSONPath selects fields, and relative image URLs resolve against the file URL. |
| `json` | `application/json` or a `+json` media type | Use `json_items` to select records in an array, then JSONPath for each field. |
| `feed` | RSS or Atom served as XML | Follows published entries and feed pagination. Field selectors apply to the linked articles. |

By default, a CDN-only origin is scoped to the directories containing its declared sources. For a feed linking to articles on another host, list both the CDN directory and the publisher's article path under `scope`. Each origin has its own robots checks, limits, and persistent challenge handling. Source URLs appear in the records, and `audit` identifies requests to CDN sources by format.

With the local example server running, this command downloads the sample catalog and generates a CSV and its HTML viewer. [Runnable spider](examples/cdn-catalog.yaml)

```sh
bin/stiletto run examples/cdn-catalog.yaml --output exports/catalog.csv
```

## CLI commands

| Command | Result |
| --- | --- |
| `discover URL --contact CONTACT --out DIR` | Inspect one public document, detect repeated rows, test selectors and report the sample count |
| `diagnose SPEC [--fixture FILE] [--suggest FILE] [--ai]` | Check archived samples or a fixture and optionally save a reviewed selector proposal to a new path |
| `export SPEC --changes-only` | Export additions, updates, and tombstones from the latest traversal |
| `validate SPEC` | Validate the specification, scope, limits, and selectors |
| `dry-run SPEC FIXTURE` | Extract records from a local HTML or JSON sample |
| `check SPEC FIXTURE EXPECTED` | Compare extracted records with the expected output |
| `run SPEC --pages N` | Process up to N queue entries and checkpoint the remaining work |
| `build SPEC --output bin/spider` | Build a static binary with the specification embedded |
| `export SPEC --format jsonl` | Write the current snapshot to standard output as JSONL |
| `export SPEC --format parquet` | Write the current snapshot to standard output as Parquet |
| `export SPEC --output FILE.csv` | Save the current snapshot as a CSV and a matching HTML viewer |
| `view FILE.csv` | Generate the HTML viewer from an existing CSV |
| `replay SPEC` | Apply the current selectors to archived public pages |
| `diff SPEC` | Show detected additions, updates, deletions, and policy withdrawals |
| `audit SPEC`, `scope SPEC`, `coverage SPEC` | Export audit events, access decisions, and observed responses by URL, respectively |
| `metrics SPEC` | Export counters in Prometheus format |
| `publish SPEC --to s3://bucket/key` | Publish a JSONL or Parquet snapshot to S3 or to GCS with a `gs://` destination |
| `notify SPEC --to DESTINATION` | Deliver changes to an HTTPS webhook or `kafka://broker/topic` |
| `doctor` | Show the Go environment, storage backend, and detected browsers |

Commands that read the checkpoint accept `--state`. The default SQLite database is `.stiletto/state.sqlite`. Set `STILETTO_STATE` to a PostgreSQL URL to use PostgreSQL. A standalone spider accepts the `run` flags as well as `--version` and `--from-archive`.

```sh
bin/stiletto build examples/catalog.yaml --output bin/books
bin/books --state .stiletto/books.sqlite --output .stiletto/books.jsonl
bin/books --version
```

The JSON summary reports pages processed, records written, changes, and queue status. Exit codes are `0` for success, `1` for an execution error, `2` for a partial result, and `3` for a blocked origin. If the spider's specification hash changes, use a new state database or explicitly start a fresh crawl. With the same hash, `--fresh` restarts traversal and uses available HTTP validators. With a different hash, it replaces that spider's checkpoint, page index, and records. Both operations preserve its audit history.

## Extraction performance

Both `stiletto run` and newly built spiders reuse `limits.workers` (default 4). Rebuild existing standalone binaries to pick up the new engine. Start with the default and measure your own workload before raising it.

- Large HTML listings, JSON arrays selected by `json_items`, and CSV catalogs can use idle CPU capacity even when all data comes from one origin. The extractor shares up to `min(limits.workers, GOMAXPROCS)` slots across pages. Small batches run inline. Row order, generated keys, and the first validation error follow source order.
- Image collection reserves the download limit in catalog order, then fetches from independent origins concurrently. It sizes concurrency for a 32 MiB target of encoded responses and limits simultaneous full decodes to 24 million pixels in total. A single permitted file can exceed the encoded target.
- Offline replay streams pages in URL order and overlaps parsing with output. The number of pages in flight uses an 8 MiB target based on the configured page byte limit, with at least one page allowed. Parsed documents, records, and HTML reports require additional memory.

Set `limits.workers` to 1 for serial processing. To reduce CPU parallelism for a particular run while keeping the same checkpoint, set `GOMAXPROCS` in the environment. You can compare extraction time and allocations on local fixtures with the included benchmark.

```sh
GOMAXPROCS=2 bin/books --state .stiletto/books.sqlite --from-archive > .stiletto/replay.jsonl
go test ./internal/extract -run '^$' -bench BenchmarkCatalog -benchmem
```

## Rendering and access

Set `render: true` to use Chromium and `wait_for` to wait for a CSS selector. To select a specific Chrome or Chromium executable, set `CHROME_BIN` to its path. The browser receives the public document and same-origin resources declared by `script[src]` or `link[href]`. A source page can declare a JavaScript data dependency with `<link rel="preload" as="fetch" href="…">`. The gateway enforces scope, robots rules, request budgets, and access classification on each resource. Each page can load up to 32 resources and uses the configured timeout and size limits.

Set `screenshot: true` to archive a PNG of the public page. Use `stiletto screenshot SPEC --url URL` to export the screenshot and `stiletto raw SPEC --url URL` to export the original response.

In anonymous mode, the engine withholds responses that negotiate cookies, indicate private content, or require authorization. It makes this decision before extraction and archiving. An explicit block stops the affected origin while other origins continue. The coverage report includes the observation time, evidence, and network route for each visited URL.

Stiletto checks `robots.txt` before dispatch. During a run it uses the site's HTTP cache lifetime, with a one-hour default and a 24-hour ceiling. Once the rules expire, it sends any saved `ETag` or `Last-Modified` validator. A matching `304` reuses those rules. `no-cache` requires revalidation, and `no-store` requires a new fetch. Stiletto expects a successful policy response to be plain text. A server or network error during validation keeps the crawler from requesting the page. [Robots caching](https://www.rfc-editor.org/rfc/rfc9309.html#section-2.4) and [HTTP revalidation](https://www.rfc-editor.org/rfc/rfc9111.html#section-4.3)

### When a site challenges the crawler

Run `bin/stiletto coverage SPEC` to see the observed HTTP status, provider evidence, and recommended action. A challenge that appears in the rendered page also appears in coverage. Use `bin/stiletto audit SPEC` for the request history, including checks of `robots.txt` and the next allowed request time.

| Observed signal | Stiletto behavior |
| --- | --- |
| Cloudflare challenge or AWS WAF challenge/CAPTCHA header | Closes the response before reading the interstitial body and stops the origin. AWS WAF can send a challenge with HTTP 202. [Cloudflare](https://developers.cloudflare.com/cloudflare-challenges/challenge-types/challenge-pages/detect-response/) and [AWS WAF](https://docs.aws.amazon.com/waf/latest/developerguide/waf-captcha-and-challenge-actions.html) |
| Explicit denial or confirmed challenge | Preserves the stop across resume and `--fresh` for the same spider and checkpoint. Contact the publisher for an approved feed, API, or access agreement. |
| HTTP 429 without a challenge | Stops the origin for the run. An explicit refresh retains its saved wait, including `Retry-After`. Review the site's quota before rescheduling. [HTTP Retry-After](https://www.rfc-editor.org/rfc/rfc9110.html#section-10.2.3) |
| Suspected verification page | Quarantines the origin for at least five minutes and records the evidence for review. |

For a JSON API that your organization licenses or that serves your own account, declare the exact endpoint as a seed and configure its authorization. The engine reads the token from the environment, marks extracted records as `OperatorEntitled`, and discards the response body after extraction.

```yaml
api_access:
  https://api.example.org/v1/own-feed:
    bearer_env: MY_FEED_TOKEN
    entitlement: Feed licensed to my organization
```

Use `STILETTO_PROXY` for a corporate proxy. A route declared for a specific origin takes precedence and stays pinned to that origin. Its request count includes `robots.txt` and Chromium resources and persists in the checkpoint.

```yaml
egress:
  https://api.example.org:
    id: south-office
    provider: corporate
    region: ar
    proxy_env: CORPORATE_PROXY_URL
    requests: 1000
    unit_cost_micros: 5
```

## Model-assisted authoring

The `new` command supports OpenAI-compatible chat endpoints, including Ollama. To use Anthropic, set `STILETTO_MODEL_API=anthropic` and use its Messages endpoint. Set `STILETTO_MODEL_URL` to the full operation URL, `STILETTO_MODEL` to the model name, and `STILETTO_MODEL_KEY` to the provider credential.

```sh
bin/stiletto new --name books --seed http://127.0.0.1:8080/catalog.html \
  --contact operator@example.org --describe "ISBN, title, and price for each book" \
  --fixture testdata/site/catalog.html --out books
bin/stiletto check books/spider.yaml books/fixture.html books/expected.json
```

The authoring tool sends the model a bounded representation of the sample, restricts proposals to extraction rules, and validates up to three proposals against the sample. It shows the YAML and up to three sample records for approval. Once approved, it saves the specification, fixture, expected records, and authoring calls. Omit `--fixture` to fetch a public sample from the seed through the gateway. With the same fixture and description, `--recording books/authoring.json` replays the saved proposals locally. A saved spider runs independently of the model provider.

## Deployment and testing

PostgreSQL allows one runner per spider by default. To distribute a crawl, start each process with `run SPEC --worker` and the same `STILETTO_STATE`. Workers share a queue and acquire a lock on the origin before dispatch. Each worker commits records and newly discovered URLs together. If it dies, PostgreSQL releases the lock and the pending page becomes available again. SQLite runners use an operating system file lock.

S3 uses the AWS SDK credential chain. GCS uses Application Default Credentials. Webhooks receive an idempotency key for each event and accept `STILETTO_WEBHOOK_TOKEN` for authentication. Kafka uses the event's idempotency key as its message key. The delivery cursor advances after acknowledgment. Consumers should use the key to deduplicate events if the sender crashes between acknowledgment and checkpointing.

For OTLP/HTTP traces, set `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`. The runtime image supports HTTP spiders. Rendering jobs need an image with Chromium. Building standalone spiders requires the Go toolchain and either access to the Go modules or a populated module cache. See the [Docker, systemd, and Kubernetes deployment templates](deploy).

```sh
make lint test
make browser     # Requires an installed Chromium browser
make postgres    # Starts a disposable PostgreSQL instance with Docker
make smoke       # Builds a spider, tests recovery after SIGKILL, and replays offline
```

The Go API exposes `stiletto.Parse`, `stiletto.Run`, middleware, and custom detectors. See the [public request and record types](pkg/sdk) and the [implementation roadmap](docs/roadmap.md).
