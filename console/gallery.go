package main

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"stiletto/pkg/sdk"
)

// These are output values, not additional fetch targets. Preserve signed
// query strings and reject non-web URLs, credentials and empty placeholders.
func photoLink(base *url.URL, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "#") {
		return ""
	}
	u, err := base.Parse(ref)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return u.String()
}

func ldText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case []any:
		if len(v) > 0 {
			return ldText(v[0])
		}
	case map[string]any:
		for _, key := range []string{"name", "value", "@value", "contentUrl", "url", "@id"} {
			if child, ok := v[key]; ok {
				return ldText(child)
			}
		}
	}
	return ""
}

func structuredImages(doc *goquery.Document, base *url.URL) []sdk.Record {
	var rows []sdk.Record
	seen := map[string]bool{}
	var visit func(any, int)
	visit = func(node any, depth int) {
		if depth > 12 || len(rows) >= maxRecords {
			return
		}
		switch v := node.(type) {
		case []any:
			for _, item := range v {
				visit(item, depth+1)
			}
		case map[string]any:
			kind := ldText(v["@type"])
			kind = kind[strings.LastIndex(kind, "/")+1:]
			switch kind {
			case "ImageObject", "Photograph":
				row := record()
				for _, key := range []string{"contentUrl", "image", "url", "thumbnailUrl"} {
					value := v[key]
					if image, ok := value.(map[string]any); ok {
						value = image["contentUrl"]
						if value == nil {
							value = image["url"]
						}
					}
					link := photoLink(base, ldText(value))
					if link == "" {
						continue
					}
					if seen[link] {
						return
					}
					seen[link] = true
					field(row, "image_url", link, "json-ld", key)
					break
				}
				if row.Fields["image_url"] == nil {
					return
				}
				for _, pair := range [][2]string{{"title", "name"}, {"description", "description"}, {"alt", "caption"}, {"width", "width"}, {"height", "height"}, {"user_name", "creator"}, {"user_name", "author"}, {"user_name", "creditText"}, {"license", "license"}, {"created_at", "dateCreated"}, {"copyright", "copyrightNotice"}} {
					if row.Fields[pair[0]] == nil {
						field(row, pair[0], ldText(v[pair[1]]), "json-ld", pair[1])
					}
				}
				field(row, "page_url", base.String(), "html", "document")
				rows = append(rows, row)
			case "ImageGallery", "CollectionPage", "ItemList", "ListItem", "WebPage", "":
				for _, k := range []string{"@graph", "mainEntity", "itemListElement", "item", "image", "associatedMedia", "hasPart"} {
					if child, ok := v[k]; ok {
						visit(child, depth+1)
					}
				}
			}
		}
	}
	doc.Find(`script[type="application/ld+json"]`).EachWithBreak(func(_ int, s *goquery.Selection) bool {
		var root any
		if json.Unmarshal([]byte(s.Text()), &root) == nil {
			visit(root, 0)
		}
		return len(rows) < maxRecords
	})
	return rows
}

func imageSource(base *url.URL, img *goquery.Selection) (string, string) {
	for _, s := range []*goquery.Selection{img, img.Closest("picture").Find("source").First()} {
		for _, attr := range []string{"data-srcset", "srcset"} {
			var best string
			var score float64
			for _, entry := range strings.Split(s.AttrOr(attr, ""), ",") {
				parts := strings.Fields(entry)
				if len(parts) != 2 {
					continue
				}
				value, err := strconv.ParseFloat(strings.TrimRight(parts[1], "wx"), 64)
				if link := photoLink(base, parts[0]); err == nil && value > score && link != "" {
					best, score = link, value
				}
			}
			if best != "" {
				return best, attr
			}
		}
	}
	for _, attr := range []string{"data-src", "data-original", "data-lazy-src", "src"} {
		if link := photoLink(base, img.AttrOr(attr, "")); link != "" {
			return link, attr
		}
	}
	return "", ""
}

func (a *attempts) gallery(ctx context.Context, raw string, doc *goquery.Document, empty bool) bool {
	base, _ := url.Parse(raw)
	images := a.job.Mode == "images"
	structured := structuredImages(doc, base)
	if len(structured) > 0 && (images || len(structured) > 1 || doc.Find("article").Length() == 0) {
		return a.publish(ctx, raw, "text/html", "Photos · JSON-LD", "ImageObject / Photograph", structured)
	}
	selector := "figure img, picture img"
	if images || (doc.Find(selector).Length() == 0 && empty) {
		selector = "img"
	}
	candidates := doc.Find(selector)
	var rows []sdk.Record
	if images || empty || candidates.Length() >= 3 {
		seen := map[string]bool{}
		candidates.EachWithBreak(func(_ int, img *goquery.Selection) bool {
			link, attr := imageSource(base, img)
			if link == "" || seen[link] || img.AttrOr("width", "") == "1" || img.AttrOr("height", "") == "1" {
				return true
			}
			seen[link] = true
			row := record()
			field(row, "image_url", link, "css", attr)
			for _, k := range []string{"alt", "width", "height", "title"} {
				field(row, k, img.AttrOr(k, ""), "css", "img["+k+"]")
			}
			fig := img.Closest("figure")
			field(row, "description", fig.Find("figcaption").First().Text(), "css", "figcaption")
			field(row, "user_name", fig.Find(`[rel~=author],[itemprop=author]`).First().Text(), "css", "figure [rel=author]")
			field(row, "license", photoLink(base, fig.Find(`a[rel~=license]`).First().AttrOr("href", "")), "css", "a[rel=license]")
			page := photoLink(base, img.Closest("a[href]").AttrOr("href", ""))
			if page == "" {
				field(row, "page_url", raw, "html", "document")
			} else {
				field(row, "page_url", page, "css", "a[href]")
			}
			rows = append(rows, row)
			return len(rows) < maxRecords && ctx.Err() == nil
		})
	}
	if len(rows) > 0 {
		return a.publish(ctx, raw, "text/html", "Gallery · images in the document", selector, rows)
	}
	if !images {
		return false
	}
	meta := func(name string) string {
		return doc.Find(`meta[property="`+name+`"],meta[name="`+name+`"]`).First().AttrOr("content", "")
	}
	for _, key := range []string{"og:image", "og:image:url", "twitter:image"} {
		if link := photoLink(base, meta(key)); link != "" {
			row := record()
			field(row, "image_url", link, "meta", key)
			field(row, "page_url", raw, "html", "document")
			for name, prop := range map[string]string{"alt": "og:image:alt", "width": "og:image:width", "height": "og:image:height", "title": "og:title", "user_name": "author"} {
				field(row, name, meta(prop), "meta", prop)
			}
			return a.publish(ctx, raw, "text/html", "Photo · metadata", key, []sdk.Record{row})
		}
	}
	return false
}
