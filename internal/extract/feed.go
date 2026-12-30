package extract

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"strings"

	"stiletto/internal/frontier"
	"stiletto/pkg/sdk"
)

// Sources reads only documented sitemap, RSS and Atom entry points.
func Sources(kind, sourceURL string, body []byte) ([]sdk.Task, error) {
	return SourcesContext(context.Background(), kind, sourceURL, body)
}

func SourcesContext(ctx context.Context, kind, sourceURL string, body []byte) ([]sdk.Task, error) {
	const atom = "http://www.w3.org/2005/Atom"
	budget := budgetFrom(ctx)
	dec := xml.NewDecoder(bytes.NewReader(body))
	type element struct {
		name xml.Name
		base string
	}
	var stack []element
	var tasks []sdk.Task
	var linkErr error
	var hasRoot bool
	add := func(base, href, kind string) {
		if strings.TrimSpace(href) != "" {
			if u, err := frontier.Normalize(base, href); err == nil {
				if !budget.consume(len(u)) {
					linkErr = ErrSampleLimit
					return
				}
				tasks = append(tasks, sdk.Task{URL: u, Kind: kind})
			}
		}
	}
	for {
		if linkErr != nil {
			return nil, linkErr
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tok, err := dec.Token()
		if err == io.EOF {
			if !hasRoot {
				return nil, fmt.Errorf("missing %s root element", kind)
			}
			break
		}
		if err != nil {
			return nil, err
		}
		switch el := tok.(type) {
		case xml.StartElement:
			name := el.Name.Local
			if len(stack) == 0 {
				if hasRoot {
					return nil, fmt.Errorf("multiple %s root elements", kind)
				}
				hasRoot = true
				if kind == "sitemap" && name != "sitemapindex" && name != "urlset" {
					return nil, fmt.Errorf("unexpected sitemap root %q", name)
				}
				if kind == "feed" && name != "rss" && name != "feed" && name != "RDF" {
					return nil, fmt.Errorf("unexpected feed root %q", name)
				}
			}
			parent := ""
			base := sourceURL
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				parent, base = p.name.Local, p.base
			}
			if kind == "feed" {
				for _, a := range el.Attr {
					if a.Name.Space == "http://www.w3.org/XML/1998/namespace" && a.Name.Local == "base" {
						base, err = frontier.Normalize(base, a.Value)
						if err != nil {
							return nil, fmt.Errorf("invalid feed xml:base: %w", err)
						}
						if !budget.consume(len(base)) {
							return nil, ErrSampleLimit
						}
					}
				}
			}
			if kind == "sitemap" && name == "loc" && (parent == "sitemap" || parent == "url") || kind == "feed" && name == "link" && parent == "item" {
				var value string
				if err := dec.DecodeElement(&value, &el); err != nil {
					return nil, err
				}
				k := "page"
				if parent == "sitemap" {
					k = "sitemap"
				}
				add(base, value, k)
				continue
			}
			if kind == "feed" && name == "link" && (el.Name.Space == atom || el.Name.Space == "") {
				var href, rel string
				for _, a := range el.Attr {
					if a.Name.Space != "" {
						continue
					}
					switch a.Name.Local {
					case "href":
						href = a.Value
					case "rel":
						rel = a.Value
					}
				}
				switch {
				case parent == "entry" && (rel == "" || rel == "alternate"):
					add(base, href, "page")
				case rel == "next":
					atomFeed := len(stack) == 1 && parent == "feed"
					rssChannel := len(stack) == 2 && stack[0].name.Local == "rss" && parent == "channel" && el.Name.Space == atom
					if atomFeed || rssChannel {
						add(base, href, "feed")
					}
				}
			}
			stack = append(stack, element{el.Name, base})
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		}
	}
	return tasks, nil
}
