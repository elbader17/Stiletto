package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"stiletto/pkg/sdk"
)

const storeURL = "https://shop.example.org/"
const allowAll = "User-agent: *\nAllow: /\n"

func TestDiscoverPublishedData(t *testing.T) {
	const cdn = "https://media.example.net/"
	for _, path := range []string{"today.csv", "exports/spring-893.csv"} {
		home := response("text/html", `<title>Products</title>
			<a href="unused.json">Low priority</a>
			<link rel="alternate" type="application/json" href="old">
			<link rel="alternate" type="application/json" href="old#again">
			<link rel="alternate" type="text/csv" href="`+cdn+path+`">`)
		home.Header.Add("Link", `</ignored>; rel="canonical", </daily>; rel="alternate"; type="application/json"`)
		log := simulate(t, job{URL: storeURL, Mode: "auto", Pages: 1}, map[string]sdk.Response{
			storeURL + "robots.txt": plainRules(allowAll),
			storeURL:                home,
			storeURL + "daily":      response("application/json", `{"error":"not ready"}`),
			storeURL + "old":        response("application/json", `[]`),
			cdn + "robots.txt":      plainRules(allowAll),
			cdn + path:              response("text/csv", "title,price\nShoes,91\n"),
		})
		if log.err != nil || !slices.Equal(log.requests, []string{storeURL + "robots.txt", storeURL, storeURL + "daily", storeURL + "old", cdn + "robots.txt", cdn + path}) ||
			len(log.rows) != 1 || log.rows[0]["title"] != "Shoes" || log.plan["url"] != cdn+path || log.plan["provider"] != "media.example.net" ||
			len(log.attempts) != 3 || !strings.Contains(log.attempts[0], "Link header") {
			t.Fatalf("%+v", log)
		}
	}
}

func TestDiscoveryBoundaries(t *testing.T) {
	const page = `<link rel="alternate" type="application/json" href="https://files.example.org/data">
		<link rel="alternate" type="application/json" href="https://unknown.net/other.json">
		<a href="/unsafe.csv" rel="nofollow">no</a>
		<a href="http://third.net/data.csv">no</a>
		<a href="https://account:pw@shop.example.org/data.json">no</a>
		<a href="https://third.net/data.csv">no</a>
		<link rel="alternate" type="text/csv" href="https://127.0.0.1/p.csv">`
	for _, test := range []struct {
		name, header string
		strict       bool
	}{
		{"sameOrigin", "", true}, {"noFollow", "nofollow", false}, {"noIndex", "noindex", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			res := response("text/html", page)
			res.Header.Set("X-Robots-Tag", test.header)
			log := simulate(t, job{URL: storeURL, Mode: "auto", Pages: 1, SameOriginOnly: test.strict}, map[string]sdk.Response{
				storeURL + "robots.txt": plainRules(allowAll + "Sitemap: https://files.example.org/map.xml"), storeURL: res,
			})
			if len(log.requests) != 2 || len(log.rows) != 0 || len(log.attempts) != 0 {
				t.Fatalf("%+v", log)
			}
		})
	}
}

func TestDiscoveryStopsDeniedOrigin(t *testing.T) {
	const cdn = "https://media.example.org/"
	log := simulate(t, job{URL: storeURL, Mode: "auto", Pages: 1}, map[string]sdk.Response{
		storeURL + "robots.txt": plainRules(allowAll),
		storeURL: response("text/html", `<link rel="alternate" type="application/json" href="`+cdn+`items">
			<link rel="alternate" type="text/csv" href="`+cdn+`more">
			<a href="/export.csv">CSV</a>`),
		cdn + "robots.txt":      {Status: 403},
		storeURL + "export.csv": response("text/csv", "product,quantity\nBook,1\n"),
	})
	if log.err != nil || len(log.rows) != 1 || len(log.attempts) != 2 || log.rows[0]["product"] != "Book" {
		t.Fatalf("%+v", log)
	}
}

func TestPublicDataInDocument(t *testing.T) {
	log := simulate(t, job{URL: storeURL, Mode: "auto", Pages: 1}, map[string]sdk.Response{
		storeURL + "robots.txt": plainRules(allowAll),
		storeURL: response("text/html", `<title>Store</title><script type="application/json">{"version":1}</script>
			<script type="application/json">{"props":{"layout":{"inventory":[{"name":"Chair","image_url":"https://any.cdn.net/1.jpg"},{"name":"Table","image_url":"https://any.cdn.net/2.jpg"}]}}}</script>
			<a href="current.csv">Download</a>`),
	})
	if log.err != nil || len(log.rows) != 2 || log.rows[0]["name"] != "Chair" || !strings.Contains(log.plan["label"].(string), "Embedded JSON") {
		t.Fatalf("%+v", log)
	}
}

func TestBrowserDynamicDiscovery(t *testing.T) {
	requireBrowser(t)
	log := simulate(t, job{URL: storeURL, Mode: "auto", Pages: 1}, map[string]sdk.Response{
		storeURL + "robots.txt": plainRules(allowAll),
		storeURL: response("text/html", `<title>Live</title><body><script>
			const a=document.createElement("a"); a.href="/out/live.csv"; document.body.appendChild(a)
			</script></body>`),
		storeURL + "out/live.csv": response("text/csv", "name,stock\nDesk,10\n"),
	})
	if log.err != nil || len(log.attempts) != 2 || len(log.rows) != 1 || log.rows[0]["name"] != "Desk" {
		t.Fatalf("%+v", log)
	}
}

func TestScopedPublishedMap(t *testing.T) {
	const cdn = "https://files.example.org/"
	const seed = storeURL + "chairs"
	for _, state := range []string{"title", "verification"} {
		t.Run(state, func(t *testing.T) {
			home := response("text/html", "<title>Store</title>")
			if state == "verification" {
				home = sdk.Response{Status: 307, Header: http.Header{"Location": {"/.within.website?redir=private"}}}
			}
			log := simulate(t, job{URL: seed, Mode: "auto", Pages: 1}, map[string]sdk.Response{
				storeURL + "robots.txt": plainRules(allowAll + "Sitemap: " + cdn + "current.xml\n"),
				seed:                    home,
				cdn + "robots.txt":      plainRules(allowAll),
				cdn + "current.xml": response("application/xml", `<urlset><url><loc>https://shop.example.org/chairs/new</loc></url>
				<url><loc>https://shop.example.org/chairs-old</loc></url><url><loc>https://unrelated.net/chairs</loc></url></urlset>`),
			})
			if log.err != nil || len(log.rows) != 1 || log.rows[0]["href"] != seed+"/new" {
				t.Fatalf("%+v", log)
			}
		})
	}
}

func TestDiscoveredSourcesCanPublishNewHints(t *testing.T) {
	initial := response("application/json", "[]")
	initial.Header.Add("Link", `<current.csv>; rel="alternate"; type="text/csv"`)
	log := simulate(t, job{URL: storeURL, Mode: "auto", Pages: 1}, map[string]sdk.Response{
		storeURL + "robots.txt": plainRules(allowAll),
		storeURL: response("text/html", `<script type="application/ld+json">
		{"@graph":[{"@type":"Organization","url":"/other.json"},{"@type":"Dataset","distribution":[{"@type":"DataDownload","contentUrl":"/v3/live","encodingFormat":"application/json"}]}]}
		</script>`),
		storeURL + "v3/live":        initial,
		storeURL + "v3/current.csv": response("text/csv", "name,price\nDesk,10\n"),
	})
	if log.err != nil || len(log.rows) != 1 || log.rows[0]["name"] != "Desk" || len(log.attempts) != 2 || !strings.Contains(log.attempts[0], "JSON-LD") || log.plan["url"] != storeURL+"v3/current.csv" {
		t.Fatalf("%+v", log)
	}
}

func TestDiscoveryFollowsHeaderOnEmptyJSON(t *testing.T) {
	seed := storeURL + "data.json"
	initial := response("application/json", "[]")
	initial.Header.Set("Link", `</v2.csv>; rel="alternate"; type="text/csv"`)
	log := simulate(t, job{URL: seed, Mode: "auto", Pages: 1}, map[string]sdk.Response{
		storeURL + "robots.txt": plainRules(allowAll),
		seed:                    initial,
		storeURL + "v2.csv":     response("text/csv", "name,stock\nPen,21\n"),
	})
	if log.err != nil || len(log.rows) != 1 || log.rows[0]["name"] != "Pen" || len(log.attempts) != 1 {
		t.Fatalf("%+v", log)
	}
}

func TestDiscoveryLimit(t *testing.T) {
	links := ""
	replies := map[string]sdk.Response{storeURL + "robots.txt": plainRules(allowAll)}
	for i, name := range []string{"alpha", "beta", "gamma", "delta", "epsilon", "unreached"} {
		links += `<a href="/` + name + `.json">Data</a>`
		if i < sourceLimit {
			replies[storeURL+name+".json"] = response("application/json", "[]")
		}
	}
	replies[storeURL] = response("text/html", links)
	log := simulate(t, job{URL: storeURL, Mode: "auto", Pages: 1}, replies)
	if log.err != nil || len(log.rows) != 0 || len(log.attempts) != sourceLimit {
		t.Fatalf("%+v", log)
	}
}
