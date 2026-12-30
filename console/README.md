# Stiletto console

Paste a URL and follow the extraction with Byte, a pixel art cat. The console runs on your computer.

![Byte with eight records from the local catalog](preview.png)

## Open the console

From the repository root on Linux with Go 1.23 or later, run

```sh
go run ./console
```

Open [127.0.0.1:7331](http://127.0.0.1:7331/) and select **Try the example**. The local catalog has two pages with four products each. Stiletto makes the HTTP requests, identifies the listings and extracts the data. The first build may need internet access to download Go modules. After that, the example works offline with **AI provider** set to **Off**.

Before visiting external sites, set `STILETTO_CONTACT` to your email address or contact page. Stiletto includes it in the User-Agent header. The console defaults to the repository URL.

```sh
STILETTO_CONTACT=operator@example.org go run ./console
```

## Extract data

- Paste one URL or use **+** to enter up to ten, one per line. Stiletto processes them in order. **Stop** cancels pending work and leaves the rows already received on screen.
- In **Automatic** mode, Stiletto looks for HTML listings, fields on a single page, JSON documents and CSV columns. When it detects HTML pagination, it follows up to three pages per URL by default. In **Settings**, set the limit from one to five. **Scrape next page** appends another batch to the table.
- Under **Activity**, select the strategy bar to inspect the selectors for each page. **Show technical details** reveals HTTP requests and response times. Try **Links**, **Images** or **CSS selector** for more control over HTML extraction. On the example page, use `.price` for prices or `h2 a` with the `href` attribute for product links.
- Open a row to inspect each value and its source, copy a field or reuse a link. **Download data** saves all fields as CSV or JSON. CSV prefixes potential spreadsheet formulas with a single quote. JSON preserves the original values.

### Optional AI providers

Enable a provider in **Settings**. In **Automatic** mode, enter a request below the URL, such as **Name and price only** or **Show armchairs with a price and an image**. The request applies to every URL in the batch.

With an empty prompt, MiniMax analyzes patterns in available structures, including listings, tables and files Stiletto already recognizes. With Codex or OpenAI, an empty prompt lets Byte ask the model about HTML groups it could not interpret locally. Other strategies work without a model.

To try this, enter **Name and price only** and select **Try the example**. **Activity** shows when Byte contacts the model, which columns it validates and whether it reuses a rule. Technical details include token counts reported by the provider. If the plan works on both pages, the second should show **Byte’s memory**.

Open **Settings** or click the provider name to choose a provider.

- **MiniMax** accepts a [pay-as-you-go API key](https://platform.minimax.io/console/keys) or an [M Plan subscription key](https://platform.minimax.io/console/plan). Open [MiniMax settings](http://127.0.0.1:7331/#minimax), choose **MiniMax-M3.1-Flash**, paste your key into **MiniMax key** and click **Save and use MiniMax**. Saving makes no provider request. **Test key · 1 request** sends a real request with a sample field, even if Byte has saved rules. After testing a new key, save it to activate it.
- **Codex · ChatGPT** uses [Codex CLI](https://learn.chatgpt.com/docs/non-interactive-mode) and your ChatGPT sign-in. It consumes your Codex allowance. The console selects this by default if it detects a session at startup. To connect, run `codex login`, choose ChatGPT, check `codex login status` and restart the console. Byte starts a temporary, read-only session in a separate directory.
- **OpenAI API** becomes available when you start the server with `OPENAI_API_KEY` in its environment. [Create a key](https://platform.openai.com/api-keys) for the appropriate organization and load it through your secret manager. Keep it out of the web console, URL and prompt. Select the API in **Settings**. The default model is `gpt-5-mini`. Set `BYTE_OPENAI_MODEL` to choose another model that supports [structured outputs](https://developers.openai.com/api/docs/guides/structured-outputs). Check [API billing](https://platform.openai.com/settings/organization/billing/) and [credits for eligible plans](https://developers.openai.com/api/docs/guides/chatgpt-api-credits).
- **Off** uses local rules. If a provider fails or runs out of quota, Byte reports the problem and continues with local rules. It never switches to a paid API on its own.

A MiniMax key entered in **Settings** stays in the local server's memory and is shared across tabs connected to that console. **Forget key** removes it immediately. After a restart, use **Connect MiniMax** to enter it again. For a server-managed key, set `MINIMAX_API_KEY` before startup and change it through the environment. The console sends the key directly to MiniMax. Set `BYTE_MINIMAX_MODEL` to choose [another compatible model](https://platform.minimax.io/docs/guides/text-models-matrix).

By default, a run allows two AI requests per URL, including automatic pagination. The second request can correct an invalid plan. You can lower the limit to one. MiniMax and the OpenAI API also offer output limits of 512, 1,024 or 2,048 tokens per request. For [MiniMax Chat Completions](https://platform.minimax.io/docs/api-reference/text-chat-openai), the limit includes reasoning tokens. Input tokens count separately. Codex manages its own context and does not use this output limit.

The model receives your prompt and a limited description of elements and columns. Keep sensitive information out of your prompt. Byte processes the rows locally. The model can choose and name columns, mark them as required and suggest a text filter copied from your request. Byte never executes generated code. This mode does not support numeric filters, sorting or totals. If the request cannot be applied, Byte reports it in **Activity** and may show the original extraction. If access restrictions leave no public data to read, there is no structure to analyze.

To check MiniMax pattern detection, leave the prompt blank and select **Try the example**. **Activity** lists candidate groups, row and field counts, the model request and the selected pattern. **Memory** means Byte validated a saved rule against fresh data. **Analyze again** starts a new extraction without reading rules from previous runs. It keeps the request limit and can reuse the pattern within the same set of pages. MiniMax rules are stored separately for each model.

Byte keeps up to 256 validated rules beside the state file, by default in `.stiletto/console.sqlite.brain.json`. Each rule corresponds to a site, request and field structure. Byte checks it against fresh data on each visit. Text filters last only for the current run. The rules file stores neither rows nor the original prompt. Browser history stores results separately.

### View photos

When images are available, the table shows a thumbnail for each matching record. Switch from **Table** to **Gallery** to see just the records with images. Select **Expand results** for more space. Click a photo to see it at full size alongside its fields. Use the on-screen arrows or keyboard arrows to browse. Press **Esc** to close the detail view.

Byte requests thumbnails as they come into view. The browser loads Unsplash photos directly from the image host. For other sites, the console requests the public image without forwarding browser cookies. It accepts JPEG, PNG, WebP, GIF, BMP and AVIF up to 8 MiB. If the host redirects, refuses the request or returns an unsupported format, inspect the original link in the record. Previews need a connection and leave CSV and JSON exports unchanged.

## How Byte chooses a strategy

Paste a URL and leave **Automatic** selected. Byte builds a fresh list of sources for each request. Each ↻ in **Activity** shows what it is trying and where it found the lead. Open the strategy bar to see which URL supplied the rows and where each field came from.

- Byte recognizes listings, HTML tables with headers, galleries, metadata and tables inside embedded JSON. It also reads RSS and Atom entries. It chooses a parser based on the actual response format. For an empty page or a title with scripts, Byte can inspect the DOM rendered by Chromium and discover additional links.
- It checks HTTP `Link` headers, JSON-LD dataset distributions and HTML links. It gives priority to declared media types over file extensions. If a file is empty, Byte can follow references published in its response headers.
- It examines sitemaps published on the page or in `robots.txt`. It filters entries by the requested site and path. If the site redirects to an access check, Byte can use a previously discovered sitemap on another allowed origin.
- Byte can check linked subdomains and explicitly published JSON or CSV files on another HTTPS host, such as a CDN. Each origin has its own rules. Choose **Settings → Source discovery → Same origin only** to limit extraction. Image previews load separately.
- For a gallery, try **Images**. Byte recognizes JSON-LD images, resolution variants, lazy loading, captions, authors, licenses and Open Graph or Twitter metadata. **CSS selector** uses the exact query you enter.

Discovery ends when Byte finds records, tries five candidate sources or runs out of leads. Nested sitemaps respect the page limit for each index. A denial stops requests to that origin. Byte respects crawl restrictions, delays and page directives. It leaves browser history and files from other projects out of the search.

### When a source yields no data

Choose how far Byte can look under **Settings → Source discovery**.

- **Automatic with public index** is the default. In **Automatic** mode, if the page and its published sources yield no usable records, Byte checks the [Common Crawl index](https://index.commoncrawl.org/) for catalogs, feeds and sitemaps. It can also look for images when other sources fail. In **Images** mode, public discovery is limited to photos.
- **Only sources published by the site** skips the public index and retains links declared by the page and its rules, including files on a CDN.
- **Same origin only** limits discovery to the origin of the URL you entered.

If your key supports [MiniMax web search](https://platform.minimax.io/docs/guides/token-plan-mcp-guide), you can enable **Find sources with MiniMax · M Plan** alongside **Automatic with public index**. This option is off by default. If published sources and Common Crawl yield no records, Byte sends the domain and generic catalog terms to the search service. It omits your prompt and URL path. This counts as one AI request for the URL. Set the limit to two to leave a request for field analysis.

Byte checks eligible public file links on the same domain, reads current responses and reports in **Activity** when it finds no usable structure. **Test key** checks access to the text model. Web search needs separate access.

An index query shares only the registrable domain, such as `example.org`. Public discovery accepts HTTPS addresses on the base domain or its `www` variant, without query parameters or custom ports. It excludes CSS selector requests, private pages, indexing exclusions and disallowed paths.

The [CDX API](https://github.com/webrecorder/pywb/wiki/CDX-Server-API) supplies links only. Each search reads a bounded page from the latest index. Byte filters the domain's results, discards blocked origins and checks each live file under its server's rules. Old links can expire. Records, prices and image dimensions come from current responses. If only images are available, Byte reports their URLs, formats and dimensions without guessing product names or prices.

### When robots.txt returns HTTP 403

Byte keeps the denial in effect. It can still look for public files on other permitted origins of the same domain. When it runs out of attempts, the console shows the earliest time it can check the rules again. Byte waits at least 15 minutes and honors longer delays requested by the server.

Starting a new extraction for that URL after the pause allows one more check of the same `robots.txt`. Byte continues only if it receives valid public rules for Stiletto or for all crawlers that allow the path. Another denial starts another pause.

Only the URL you submit can trigger this review. Byte never schedules it in the background. It does not apply to access challenges, authentication requests or blocked pages. The CLI retains its usual restrictions.

### Manual imports

For compatibility, `POST /api/scrape` supports the explicit modes `unsplash-api` and `unsplash-lite`. Both stay outside **Automatic** mode even when a key is configured. The first uses `UNSPLASH_ACCESS_KEY` or the `X-Unsplash-Access-Key` header. The second reads the online Lite catalog table for that request. Each import ends when the specified source is exhausted.

## Looking after Byte

![Byte searches, scans a page, connects and recharges](byte.gif)

Select **Try the example** to watch Byte at work. During a search, Byte turns its head and its bionic eye pulses. A red beam scans each page. When records arrive, Byte connects a cable to the server and data travels to its collar. If a response arrives all at once, you can inspect the data and rewards while the animation finishes. With reduced motion enabled on your system, each state appears as a still image.

Byte alerts you if an extraction fails or returns no results. Between pages, it may mention a title it found. The summary counts rows with prices, images or links. When it cannot recognize those fields, it counts records.

Each completed URL with records earns 10 XP plus 5 per row, up to 100 XP. Byte also earns one serving of food plus another for every 25 records. An extraction with 1,000 records earns 100 XP and 41 servings. The meter shows total XP and the next target. Byte levels up every 100 XP and unlocks a bell at level 2 and a crown at level 5.

On upgrade, Byte credits missed rewards for older Unsplash Lite imports and local copies still in browser history. This happens once, works with summaries and preserves current energy. Viewing a saved extraction never grants rewards again.

Byte uses 10 energy points for each successful extraction with data and 2 per hour. **Feed** gives Byte a fish and restores up to 25 points, capped at 100. The battery above its head shows the new charge. You can feed Byte during an extraction. Click Byte or press **Tease** to see its fangs. You can rename Byte and track goals under **Achievements**. You can keep scraping even at zero energy.

## Scope and storage

The console reads public pages up to 4 MiB and sitemaps up to 16 MiB (52 MiB decompressed). It respects robots.txt and per-site limits. Each URL is limited to 1,000 records and 90 seconds per run. The server blocks private addresses except for its own local example.

Pagination stays on the chosen origin. For an HTTPS homepage with no path or query, the site's robots.txt may redirect permanently to the same domain with or without `www`. The console checks the rules at the destination before requesting the homepage. For robots.txt alone, the console can read explicit public rules for Stiletto or all crawlers even if the response sets cookies. It discards those cookies. Page privacy checks and CLI defaults stay in effect.

Progress and history are specific to the browser profile and port. Browser storage retains the last 20 requests. Large results may keep only a summary. Download anything you want to keep. URLs, including query strings, can appear in both browser history and the local audit log. Keep secrets out of URLs.

The server stores the audit log and access limits separately in `.stiletto/console.sqlite`. Clearing browser history leaves those rules in effect.

| Startup option | Effect |
| --- | --- |
| `-port 7332` | Listen on port 7332 on 127.0.0.1. |
| `-state /path/to/console.sqlite` | Use a different audit database. |
| `-dev` | Serve files from `console/web` in the repository so you can edit without rebuilding. The regular executable embeds the assets and fonts. |

## Build and test

Run these commands from the repository root. The browser-side tests use Node.js 22 or later.

```sh
go build -o bin/stiletto-console ./console
go test ./console
node --test console/*.test.mjs
```

Run `make browser` with Chromium installed to check the console, the local catalog and the CSV viewer. Set `CHROME_BIN` to select a browser executable.

The optional command `BYTE_TEST_CODEX=1 go test ./console -run TestBrainLive -count=1` sends a real request with sample fields to Codex and consumes quota.
