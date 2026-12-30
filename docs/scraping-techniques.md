# Scraping techniques in Stiletto

Start with the smallest published source that contains the fields you need. A catalog can give you hundreds of model numbers in one response. A sitemap can give you hundreds of URLs while telling you very little about the products on those pages. Decide what each row should represent before writing selectors.

| What the publisher provides | Technique | Unit of extraction |
| --- | --- | --- |
| A downloadable catalog on a CDN | [Read the published file](#reading-a-published-catalog-from-a-cdn) | One CSV row, JSON Lines object or selected JSON object |
| Repeated cards, table rows, or a detail page | [Select HTML elements](#extracting-records-from-html) | One matched element or the entire document |
| A JSON endpoint or structured product metadata in HTML | [Query structured data](#querying-json-and-json-ld) | One selected object or one page with matching metadata |
| An XML sitemap, RSS feed, Atom feed, or next-page link | [Discover published URLs](#discovering-urls-and-following-pagination) | A queued URL whose response can supply records |
| A page that populates fields after JavaScript runs | [Render the document](#rendering-javascript-dependent-pages) | The DOM captured when the target element is ready |
| Catalog photos, illustrated specifications, or historical listings | [Match evidence to a record](#matching-photos-and-historical-evidence) | An image or observation associated with an exact identifier |

See the [catalog workflow](catalog-workflow.md) for executable examples of discovery, source precedence, quality gates, downloadable images, and selector diagnostics.

## Reading a published catalog from a CDN

A content delivery network (CDN) distributes files from servers closer to readers. The publisher supplies the file and defines its contents. For scraping, the advantage comes from the **representation**. If a retailer publishes one CSV with a row per product, the spider can read the whole catalog without visiting a detail page for each SKU. A CDN that serves only photos can supply those photos, but a catalog or product page still has to establish which photo belongs to which item. [MDN glossary of content delivery networks](https://developer.mozilla.org/en-US/docs/Glossary/CDN)

1. **Identify a published entry point.** Use the catalog link in the publisher's export page, feed directory, or integration documentation. Record the URL, format, and the identifier the publisher uses for each item. A link to a JPEG establishes the location of one asset. A link to a CSV with an `image` column can establish the association for every row.
2. **Declare the URL and scope.** Put the file under `cdn_sources` with a `format` of `csv`, `json`, `jsonl` or `feed`. Stiletto queues that exact URL. By default, an origin used only for CDN sources is restricted to the declared files' directories. For a feed on one host that links to articles on another, explicitly list both origins and the intended path prefixes under `scope`.
3. **Fetch and check the response.** The CDN origin has its own robots policy and request budget. Stiletto checks access, HTTP status, and the response media type before parsing. A URL ending in `.csv` that serves HTML cannot produce catalog rows. A confirmed challenge stops requests to that origin. CDN extraction depends on a publisher-provided data source and carries the same access checks as other entry points.
4. **Map the file to records.** Use the publisher's SKU as a string field and list it under `key`. Keep leading zeros and variant suffixes. Use numeric conversion for quantities and prices when the file uses a compatible number format. The exported source URL is the catalog URL, so the pair of source URL and SKU identifies where to check a value.

| Declared format | Accepted response | How the parser uses it |
| --- | --- | --- |
| `csv` | `text/csv` | Reads UTF-8, accepts an optional byte-order mark, and uses the first row as column names. Quoted commas are part of a field. Blank or duplicate headers and rows with the wrong number of cells cause an error. Each row is available to JSONPath as an object with string values. |
| `json` | `application/json` or a media type ending in `+json` | Parses the document and applies `json_items` to select records. Each field's JSONPath is evaluated relative to the selected record. Without `json_items`, the root is one candidate record. |
| `jsonl` | `application/jsonl`, `application/ndjson` or `application/x-ndjson` | Each nonblank line must be a UTF-8 JSON object. Omit `json_items`. A malformed line invalidates the whole document. [Two book records](../testdata/site/publisher/books.jsonl) |
| `feed` | XML, RSS, Atom, or RDF/XML media types accepted by the feed reader | Extracts entry links and feed pagination. Field selectors run against the linked pages. The feed and those pages both count toward the traversal limits. |

### Run the CDN example locally

The checked-in catalog contains this header and first row. The quotes preserve the comma in the title. [CSV fixture](../testdata/site/publisher/catalog.csv)

```csv
sku,title,price
BK-101,"Coasts, Rivers and Lakes",18.50
```

The spider maps `$.sku`, `$.title`, and `$.price` to fields and uses `key: [sku]`. The first record's fields are shown below. The change from `18.50` to `18.5` is the result of parsing the price as a number. [Runnable CDN spider](../examples/cdn-catalog.yaml)

```json
{"sku":"BK-101","title":"Coasts, Rivers and Lakes","price":18.5}
```

From the repository root, test parsing directly against the fixture.

```sh
make build
bin/stiletto validate examples/cdn-catalog.yaml
bin/stiletto dry-run examples/cdn-catalog.yaml testdata/site/publisher/catalog.csv
```

To exercise HTTP, robots checks and export, serve the same file in a separate terminal. The loopback server stands in for the publisher's host.

```sh
python3 -m http.server 8080 --bind 127.0.0.1 --directory testdata/site
```

```sh
bin/stiletto run examples/cdn-catalog.yaml --state .stiletto/techniques.sqlite --output exports/techniques-catalog.csv
bin/stiletto audit examples/cdn-catalog.yaml --state .stiletto/techniques.sqlite
```

On the first run with a new checkpoint, expect one processed queue entry, two records (`BK-101` and `BK-102`), and a CSV with a sibling HTML viewer. The audit includes a robots request and a request with kind `cdn-csv`. Both catalog rows carry the same source URL. The `pages_processed` count describes queue entries, so it differs from both the row count and the number of HTTP requests.

If another catalog includes a column named `image`, add `image_url: {jsonpath: '$.image', type: url}` under `fields`. For a file at `https://cdn.example.org/publisher/catalog.csv`, the value `photos/BK-101.jpg` resolves to `https://cdn.example.org/publisher/photos/BK-101.jpg`. This produces a URL field. Saving the bytes for offline viewing is a separate step described under [matching photos](#matching-photos-and-historical-evidence).

## Extracting records from HTML

Use the repeating element that represents one entity as the boundary of the record. In the book fixture, one `article[itemtype="Book"]` contains both the title and price. Scoping the selectors to that article keeps the price attached to its book even if the publisher reorders the list. Without `items`, Stiletto evaluates the fields once against the document. [HTML fixture](../testdata/site/catalog.html) · [Catalog spider](../examples/catalog.yaml)

```yaml
items: 'article[itemtype="Book"]'
fields:
  isbn: {css: '[data-isbn]', attr: data-isbn, required: true}
  title: {css: h2, required: true}
  price: {xpath: './/span[@class="price"]', type: currency, required: true}
key: [isbn]
```

- **CSS** finds an element by its tag, class, or attributes. By default Stiletto reads the text of the first match. Use `attr` to read an attribute such as `data-isbn`, `href`, or `src`. In this example the identifier `001` remains a string.
- **XPath** expresses a relationship in the element tree. The leading dot in `.//span[@class="price"]` starts the search at the current article. In the fixture the text is `$12.50`, which `currency` converts to the number `12.5`. Supply a separate currency field when the denomination matters. This converter handles a decimal point and trims supported edge symbols. Localized values such as `1.299,95 €` need separate normalization.
- **Regular expressions** extract text that follows a pattern within the selected item's text. For `Model: BK-101`, the field rule `regex: 'Model: (BK-[0-9]+)'` returns `BK-101`. The first capture group supplies the value, or the whole match if the pattern has no group. This works well for labeled codes inside prose.

An unmatched optional field is omitted. A missing required field or failed type conversion fails extraction for that page or catalog. If the outer `items` selector matches zero elements, there are zero candidate rows and even required fields never run. Check the expected row count as well as the values when testing a selector.

HTML tables need special care when one cell spans several rows. For example, a model printed once beside three part numbers may use `rowspan="3"`. Selecting the second table row alone would lose its model. In report preparation, expand each spanning cell across the rows it covers, reset it when the span expires, then emit one row for each model and part-number pair. This preserves the publisher's grouping and avoids assigning a part to the following model.

## Querying JSON and JSON-LD

**JSON APIs** already expose a hierarchy of named values. In the weather fixture, the root object contains an `observations` array. The spider applies `json_items: '$.observations[*]'` to create two rows, then reads `$.station` and `$.temperature` within each row. For a root array, use `$[*]`. A scalar field takes the first match, so put the expression that expands an array in `json_items`. [JSON fixture](../testdata/site/observations.json) · [API spider](../examples/api.yaml)

```sh
bin/stiletto dry-run examples/api.yaml testdata/site/observations.json
bin/stiletto preview examples/jsonl.yaml testdata/site/publisher/books.jsonl
bin/stiletto verify examples/paged-api.yaml testdata/site/weather/weather.suite.json
```

**JSON-LD** is structured data a publisher can embed in an HTML `script` element of type `application/ld+json`. For a product page with a top-level product object, these field rules read its identifier and an image supplied as a single URL. [JSON-LD in HTML](https://www.w3.org/TR/json-ld11/#embedding-json-ld-in-html-documents)

```yaml
fields:
  sku: {jsonld: '$.sku', required: true}
  image_url: {jsonld: '$.image', type: url}
key: [sku]
```

Inspect the actual script before choosing the path. If `image` is an array of URLs, `$.image[0]` selects its first entry. If the product is inside `@graph`, select the product object in that graph. Stiletto examines the JSON-LD scripts inside the current HTML selection and returns the first matching value for each field. On a multi-product page, scope the record to the relevant item or use a dedicated product page so a recommendation cannot supply another item's photo.

For an API licensed to the operator, `api_access` ties a bearer token from an environment variable and a description of the entitlement to one exact seed URL. A successful eligible JSON response produces `OperatorEntitled` records. The engine extracts its fields, discards the private response body, and ends traversal at that response. [API configuration](../README.md#rendering-and-access)

## Discovering URLs and following pagination

- **JSON pagination.** In the [weather example](../examples/paged-api.yaml), `json_next: '$.links.next'` reads the link once from the document root. The first page points to `second.json`. The second has no further page. The suite checks three stations across both responses. Choose a field containing a published URL. Stiletto resolves strings as URL references, so a bare cursor would be interpreted as a relative path.

- **HTML pagination.** A `follow` selector such as `a[rel="next"]` reads the matching elements' `href` attributes. A relative link resolves against the page URL or its valid HTML `base`. In the book example, the first page supplies one book and a link to the second page. A depth limit of one allows that single hop. [Pagination example](../examples/catalog.yaml)
- **Sitemaps.** Declare a publisher's XML URL under `sitemaps`. In a sitemap index, `sitemap/loc` identifies another sitemap. In a URL set, `url/loc` identifies a page to fetch. Each level consumes a hop. A sitemap's optional `lastmod` refers to the publisher's modification date. When producing an inventory of sitemap metadata, preserve that date separately from the retrieval date. Stiletto's sitemap entry point uses these documents for link discovery. [Sitemap protocol](https://www.sitemaps.org/protocol.html)
- **RSS and Atom.** Declare a feed under `feeds`. The parser reads RSS item links or Atom entry links and queues the corresponding pages. On paged feeds it follows a feed-level next link, honors inherited `xml:base`, and applies the same scope and depth limits to later pages. The example extracts the headline and publication date from the linked article. [Runnable feed spider](../examples/feed.yaml) · [Feed paging standard](https://www.rfc-editor.org/rfc/rfc5005.html#section-3)

The queue deduplicates normalized URLs per spider. Normalization removes fragments and default ports, resolves relative paths and normalizes query parameter ordering. Distinct query values can still identify different pages. Explicit `scope` entries define the permitted origin and path prefixes. Redirect destinations are checked against that scope.

## Rendering JavaScript-dependent pages

When the initial HTML contains only an empty container, inspect whether the publisher supplies the fields in a documented JSON endpoint, a catalog, or embedded data. If a script actually builds the target elements, use `render: true` and a CSS `wait_for` such as `article[data-sku]`. Chromium executes the page in an isolated context. Once the selector is ready, Stiletto captures the DOM and applies the usual HTML field selectors.

The browser receives the initial document and up to 32 distinct same-origin script, stylesheet, XHR or fetch resources declared by the document's `script[src]` or `link[href]` elements. A publisher can declare a data dependency with `<link rel="preload" as="fetch" href="/catalog.json">`. Each resource passes through the crawl gateway. Pages that depend on undeclared requests or interactive sessions can therefore remain incomplete. An archived DOM lets you inspect what the selectors actually saw, and `screenshot: true` requests a PNG for visual inspection. [Renderer implementation](../internal/render/render.go)

## Matching photos and historical evidence

A URL-valued field is part of normal spider extraction. Cross-source matching, downloading image files, extracting illustrations from PDFs and packaging an offline photo collection are report preparation steps. The following workflow can be applied to an exported product catalog.

1. **Find the image belonging to the item.** In a product card, read the SKU and the nested image together. On a detail page, compare the exact model with the product's structured `sku` or `mpn` and its `image` value. A page-wide `og:image` may point to a brand logo. A matching product image in the structured data gives you another way to check that association.
2. **Preserve the variant and source.** Keep suffixes that designate finish, size or configuration. Record the model, the listing or document URL, the publisher, the original image URL when available, and the retrieval date. For a specification PDF, match the illustration to the printed model and retain the page number. If the page covers several variants and the picture cannot be assigned to one, leave the photo field empty.
3. **Verify the file.** For an offline report, fetch the published asset under its host's crawl rules and access limits. Check the media type, decode the image, and review thumbnails together. Decoding catches an HTML error page saved as a JPEG. Visual review catches a valid image that depicts only a logo or placeholder.
4. **Make it portable.** Save confirmed files beside the CSV and write paths such as `./images/BK-101.webp` into `image_url`. Run `stiletto view` on that CSV to generate thumbnails and an enlarged preview. Keep the HTML, CSV and image directory together. The standard viewer embeds the tabular data and loads images from their recorded locations. A custom single-file report can embed the verified image bytes during packaging. Test it with the network disabled. [CSV viewer](../README.md#browse-a-csv-export)

**Extracting a photo from a PDF.** For a locally saved specification sheet, first identify the page that labels the product. The following Poppler commands list the embedded images on page one and then extract them into an existing working directory.

```sh
pdfimages -f 1 -l 1 -list specification.pdf
pdfimages -f 1 -l 1 -png specification.pdf product
```

Open the extracted images beside the page. A publisher may store the product photo, its transparency mask, a logo and a dimension drawing as separate objects. The object's sequence number carries no information about which model it depicts. Match the photograph against the page caption and visible features such as the door hinge or finish. Store the PDF URL with a page reference alongside the selected photo. Poppler and the matching step run outside the spider.

**Using a public archive index.** Look up the publisher's documented URL or path in the index. Keep the original URL and capture timestamp for each observation, then group repeated captures by exact product identifier. An index entry establishes that the URL was observed on that date. To add a price, find a dated listing or captured page that shows the amount and exact model together. Keep the observation date, retrieval date and evidence URL with the value. This preserves the distinction between a historical price and current availability.

## Request pacing, checkpoints and verification

**Pace requests per origin.** Each origin gets one active request at a time. Its robots checks, pages, and rendered dependencies share a budget. Stiletto combines the configured delay with the site's crawl delay, advertised quotas, response latency, and `Retry-After`. Transient failures can be retried within the configured limit. An ordinary HTTP 429 stops that origin for the run and preserves its wait. A suspected verification page is quarantined. An explicit denial or confirmed challenge persists across resume and refresh for the same checkpoint. [Gateway implementation](../internal/politeness/gateway.go)

**Check what can be used.** The gateway evaluates the rules for Stiletto before fetching a target URL. A usable public response then passes access classification before extraction. For example, a successful HTML response that sets a cookie is held in anonymous mode. Content directives also matter. On an HTML page, `nofollow` suppresses traversal, `noindex` suppresses record extraction and archiving, and `noarchive` suppresses the saved page body while allowing eligible fields to be extracted. [Access classifier](../internal/datascope/datascope.go) · [Extractor](../internal/extract/extract.go)

**Track identity and changes separately.** A stable `key` identifies the entity across runs. Stiletto hashes the extracted fields to detect a change and records the source body hash separately. A price change can update the same SKU. A markup change can alter the body hash while leaving every extracted field unchanged. Without an explicit key, record identity uses the page URL and row position, so reordering a catalog can change which item occupies a key.

**Resume, refresh, or replay.** Records, discovered links and progress are committed in one transaction. A normal resume continues queued work. With the same specification, `--fresh` revisits the sources and can send saved `ETag` or `Last-Modified` validators for eligible HTTP requests. A `304` allows Stiletto to reuse the archived representation. `replay` runs selectors against locally archived pages without contacting the publisher. A response that could not be archived cannot supply a body for replay. [HTTP cache validation](https://www.rfc-editor.org/rfc/rfc9111.html#section-4.3)

| Question after a run | Command | What to inspect |
| --- | --- | --- |
| Do my selectors read the right rows? | `dry-run SPEC FIXTURE` | Field values and keys against the known input |
| Does the new spider preserve catalog data? | `compare SPEC CANDIDATE SUITE.json` | Whether extraction succeeded, lost keys, changed fields and coverage |
| What is in the published snapshot? | `profile SPEC` and `query SPEC` | Coverage, statistics and filtered records with field evidence |
| Did the spider reach this source? | `audit SPEC` | Robots decision, request kind, URL, HTTP status and checkpoint details |
| Why was a successful response held? | `scope SPEC` | Access classification and reason, such as cookie negotiation |
| Which visited sources were challenged or rate-limited? | `coverage SPEC` | Latest observed status, signal and suggested action for each visited URL |
| Did an entity change? | `diff SPEC` | Change events with the record key and the before/after fingerprints, or a deletion |

Prefix the command with `bin/stiletto` and use the same `--state` as the crawl for checkpoint queries. A successful parser test proves what the fixture contains. For a live export, also compare the expected keys and row count against the CSV, open the HTML, and check a known record back to its source.
