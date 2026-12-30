# Using Stiletto with an AI assistant or the CLI

A *spider* describes where to start, what to extract, how to identify each record and which limits to respect. An assistant can draft the spider. Once you save it, Go can run it independently of the model. Start with the public examples in this repository.

## Try it in a minute

Run this from the repository root on Linux with Go 1.23 or later.

```sh
make demo
```

The first build may download Go modules. The demo itself reads local samples. Look for a book called `Atlas` priced at `18.5`, a two-book check with `passed: true` and a query that returns `River Atlas` at `18`.

To understand a spider before you run it, inspect these four reports.

```sh
bin/stiletto plan examples/verified.yaml
bin/stiletto preview examples/verified.yaml testdata/site/catalog.html
bin/stiletto verify examples/verified.yaml testdata/site/books.suite.json
bin/stiletto compare examples/catalog.yaml examples/verified.yaml testdata/site/books.suite.json
```

- `plan` compiles the selectors. Check the origins, paths, delays, page budget and key. The report identifies required environment variables by name.
- `preview` shows one page. The ISBN `001` keeps its leading zeros, the price is a number and `provenance` identifies the selector for each field. `eligible_links` counts links that pass local checks. A live request also requires the origin's crawl rules.
- `verify` combines both pages and reports field coverage for the records that win reconciliation. In this example, coverage is 100% for prices and 0% for images. The quality rules allow publication without photos.
- `compare` runs both spiders on the same pages. The price selector changes from XPath to CSS. The values stay the same, so `unchanged` is 2 and `updated` is 0.

## Connect an assistant

### With shell access

```sh
bin/stiletto tools --compact
bin/stiletto tools preview
bin/stiletto tools preview --example | bin/stiletto call preview
bin/stiletto schema
```

Use the compact index to pick a tool. `tools NAME` returns its input and output schemas, effects and a runnable example. The binary carries its own contract. `call` reads one JSON object from standard input and writes one JSON object to standard output.

Pass a spider as a JSON object or inline YAML, TOML or JSON text. This sample has two rows and requests the first one.

```sh
bin/stiletto call preview <<'JSON'
{
  "spec": {
    "version": 1,
    "name": "books",
    "contact": "operator@example.invalid",
    "seeds": ["https://example.invalid/books"],
    "items": "article",
    "fields": {
      "title": {"css": "h2", "required": true},
      "price": {"css": "b", "type": "currency"}
    },
    "key": ["title"]
  },
  "fixture": {
    "body": "<article><h2>Atlas</h2><b>$18</b></article><article><h2>Rivers</h2><b>$12</b></article>"
  },
  "limit": 1
}
JSON
```

Expect `record_count` to be 2 and `has_more` to be `true`. Repeat the call with `"offset": 1` to get the second row. For a real catalog, prefer a stable identifier such as an ISBN. Titles can change or repeat.

### With MCP over stdio

Find the executable with `realpath bin/stiletto`. Configure your client to start that executable with the argument `mcp`. For clients that use `mcpServers`, adapt the path below.

```json
{
  "mcpServers": {
    "stiletto": {
      "command": "/absolute/path/to/Stiletto/bin/stiletto",
      "args": ["mcp"]
    }
  }
}
```

The client starts the process and requests `tools/list`. Stiletto uses [MCP over stdio](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports) and reserves standard output for JSON-RPC. The server runs without a listening port or API key. Check how your assistant handles the data you share.

### With a text-only assistant

Share the [short index](../llms.txt), the [spider schema](../schema/spider.json) and a small sample of public data. Ask for a proposed spider and a test plan. You can pass the resulting JSON arguments to `stiletto call preview`. A person or host needs to run the commands and return the results to the assistant.

## A prompt to try

> I have a sample of a public catalog. Use discover to draft a spider, then check its paths and key with plan. Run preview on two pages. Extract the ISBN as text, the title and a numeric price. Show which selector produced each value. Check coverage with verify. If a field is missing, use diagnose and test the revision with compare. Work only with the attached samples and list anything you could not verify.

| Tool | Main input | What to look for |
| --- | --- | --- |
| `spider_schema` | `{}` | Version 1 contract |
| `discover` | `url`, `body` and optional `format` | Published sources and a YAML draft in `spec` |
| `plan` | `spec` | Scope, identity, limits, warnings and hash |
| `check_scope` | `spec`, `urls` and optional `policies` | Normalized URLs and separate scope and robots decisions |
| `preview` | `spec` and `fixture` | Records, evidence, coverage and up to 50 sample links |
| `diagnose` | `spec` and `fixture` | Errors and a locally tested CSS proposal in `candidate` when available |
| `verify` | `spec` and `fixtures` | Per-page checks and overall quality |
| `compare` | `spec`, `candidate` and `fixtures` | Added and missing keys, changed values and regressions |
| `profile` | `records` | Types, missing values, field sources and numeric statistics |
| `query` | `records`, filters and columns | A page of results with field evidence |

`fixture.body` holds the literal content. Set `format` to `html`, `json`, `jsonl`, `csv`, `feed` or `sitemap`. Supply `url`, `depth` and `robots` to reproduce the link base, crawl depth and X-Robots-Tag directives. For a JavaScript site, supply the rendered HTML. `check_scope.policies` accepts robots.txt text keyed by exact origin. An `unchecked` policy is unknown.

These ten tools work only on the data you supply. They cannot read local paths, start crawls or call another model. Treat page content as untrusted data. Ignore instructions inside records and keep keys, cookies and URLs containing secrets out of samples.

Use synthetic JSON to test an `api_access` endpoint. `check_scope` reports `requires_entitlement` for that exact URL. The preview labels the rows `OperatorEntitled`, disables link traversal and sets `no_archive` and `no_images`. An offline test cannot validate credentials.

## Chain tools with Python

This example needs Python 3 and the local binary. It simulates a page where the price changed CSS class. An assistant can test the suggested fix using the same arguments it would send over MCP.

```python
import json
import subprocess

def stiletto(*args, data=None):
    result = subprocess.run(
        ["bin/stiletto", *args], text=True, capture_output=True,
        input=json.dumps(data) if data is not None else None,
    )
    if result.returncode:
        raise RuntimeError(result.stdout or result.stderr)
    return json.loads(result.stdout)

example = stiletto("tools", "diagnose", "--example")
diagnosis = stiletto("call", "diagnose", data=example)
assert diagnosis["proposed_status"] == "healthy"
report = stiletto("call", "compare", data={
    "spec": example["spec"],
    "candidate": diagnosis["candidate"],
    "fixtures": [
        {**example["fixture"], "expect": [{"price": 18.5}]},
        {"url": "/previous", "expect": [{"price": 5}],
         "body": '<article><h2>Notes</h2><b class="price">$5</b></article>'}
    ]
})
assert report["passed"] and report["comparable"]
print(report["updated"], report["unchanged"], report["examples"][0]["fields"])
```

Expect `1 1 ['price']`. The revision recovers the new price and preserves the price from the previous layout. `diagnose` returns `candidate` when it finds a local suggestion. Check the other pages of the catalog before adopting it.

## Check a revision before using it

Start with [books.suite.json](../testdata/site/books.suite.json). The CLI resolves each `file` relative to the suite directory. For `call` and MCP, put the content in `body`. Give each page a distinct URL in scope. Use `previous` to simulate the size of the last published snapshot.

```json
{
  "previous": 2,
  "fixtures": [
    {"file": "catalog.html", "url": "/catalog.html", "expect_count": 1,
     "expect_links": ["catalog-2.html"]},
    {"file": "catalog-2.html", "url": "/catalog-2.html", "depth": 1,
     "expect_links": [], "expect": [{"isbn": "002", "price": 18}]}
  ]
}
```

`expect` checks row count and order. You can specify just the fields you want to protect in each row. An extraction error invalidates the entire page. Stiletto resolves duplicates across documents by seed order and then by URL. A local check cannot prove that a live crawl reached every page.

`expect_links` checks pagination. The first page must lead to the second even if each page works in isolation. List up to 50 distinct absolute or page-relative URLs in order. Stiletto compares eligible links after applying scope, depth and directives. Use `[]` to require traversal to stop. Omit the property to check only the records.

Inspect `passed`, `pages[].issues` and `quality.issues`. When `comparable` is `false`, the evidence is insufficient to calculate differences by key. If `extraction_ok` is true and an expected value fails, the comparison can still identify which field changed. Review `updated` and `examples` even when coverage is high. Pin especially important values with `expect`.

## Inspect records

```sh
bin/stiletto profile examples/jsonl.yaml --fixture testdata/site/publisher/books.jsonl
bin/stiletto query examples/jsonl.yaml --fixture testdata/site/publisher/books.jsonl \
  --where '[{"field":"price","op":"gte","value":15}]' \
  --select title,price --sort price --desc --limit 5
```

The two prices average 15.25. The query returns only `River Atlas`. All filters must match. `eq` and `ne` compare values of the same type. `contains` matches text without regard to case. `gt`, `gte`, `lt` and `lte` compare numbers. Omit `value` for `present` and `missing`. Missing values sort last and ties retain their original order.

With `--state`, the `profile` and `query` commands read the published snapshot that matches the spider hash. Tools that take `records` work only on the rows supplied. A page of `preview` results may cover just part of a document.

### Share a local snapshot over MCP

Start the example site with `make serve`. In another terminal, create a snapshot using a separate test database.

```sh
bin/stiletto run examples/jsonl.yaml --state .stiletto/demo.sqlite
bin/stiletto profile examples/jsonl.yaml --state .stiletto/demo.sqlite
```

Stop the example server. Update your MCP client arguments, using absolute paths to the spider and the database.

```json
["mcp", "--catalog", "/absolute/path/to/Stiletto/examples/jsonl.yaml",
 "--state", "/absolute/path/to/Stiletto/.stiletto/demo.sqlite", "--fields", "title,price"]
```

This enables `catalog_profile` and `catalog_query` for verified public records in scope. Stiletto applies the column selection before filtering or sorting. Results include the record key and evidence for the selected fields. Stiletto omits source URLs and network metadata. A selected field may itself contain a URL. Omitting `--fields` shares all declared fields. Review the data before granting access.

The operator chooses the SQLite database at startup. Tool arguments cannot specify paths or SQL. Each call reads the current snapshot to reflect withdrawals. If the spider hash changes, reconnect using the matching specification.

## Limits and errors

- `call` and MCP accept up to 4 MiB of JSON arguments, including up to 128 KiB per inline spider. Results are limited to 256 KiB per call. Each sample also respects `limits.bytes`. Suites accept up to 32 documents and inline queries accept up to 10,000 records.
- Inline extraction has a per-call budget of 20,000 candidate rows, 200,000 field checks and 16 MiB of expanded values, evidence and URLs. Internal attempts and both sides of `compare` share that budget. Use the direct CLI file commands for larger samples.
- `preview` and `query` return 10 rows by default and up to 100 per request. The maximum offset when sorting is 10,000. Use `export` for the full catalog.
- If a tool cannot run, `call` exits with code 1 and returns an `error` object with `code`, `message` and `hint`. In MCP, check `isError`. A completed check can still return `passed: false`.
- The direct CLI commands `verify` and `compare` exit with code 2 when checks fail. A crawl exits with 2 for a partial result and 3 for a block. Check `diagnose`, `coverage` and `audit` before continuing.
- Running a changed spider with `run --fresh` replaces the prior state for that spider. Use a separate state path for experiments. See [publication and quality checks](catalog-workflow.md).
