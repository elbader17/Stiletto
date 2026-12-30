package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"stiletto/pkg/sdk"
)

func isFeedMedia(ct string) bool {
	switch ct {
	case "application/rss+xml", "application/atom+xml", "application/xml", "text/xml":
		return true
	}
	return false
}

type feedEntry struct {
	Title       string `xml:"title"`
	Summary     string `xml:"summary"`
	Description string `xml:"description"`
	Date        string `xml:"pubDate"`
	Updated     string `xml:"updated"`
	Price       string `xml:"price"`
	Image       string `xml:"image_link"`
	Thumbnail   struct {
		URL string `xml:"url,attr"`
	} `xml:"thumbnail"`
	Enclosure struct {
		URL  string `xml:"url,attr"`
		Type string `xml:"type,attr"`
	} `xml:"enclosure"`
	Links []struct {
		Text string `xml:",chardata"`
		Href string `xml:"href,attr"`
		Rel  string `xml:"rel,attr"`
	} `xml:"link"`
}

// Extract the entries themselves. Never navigate to links found in a feed.
func (a *attempts) readFeed(ctx context.Context, raw, media string, body []byte, noImages bool) error {
	base, _ := url.Parse(raw)
	dec := xml.NewDecoder(bytes.NewReader(body))
	var rows []sdk.Record
	seen := make(map[string]bool)
	var label, item string
	for len(rows) < maxRecords {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		token, err := dec.Token()
		if err == io.EOF && item != "" {
			break
		}
		if err != nil {
			return errors.New("The XML feed is incomplete.")
		}
		el, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		if item == "" {
			switch el.Name.Local {
			case "rss", "RDF":
				label, item = "RSS", "item"
			case "feed":
				label, item = "Atom", "entry"
			default:
				return errors.New("The XML document contains no RSS or Atom feed.")
			}
			continue
		}
		if el.Name.Local != item {
			continue
		}
		var entry feedEntry
		if dec.DecodeElement(&entry, &el) != nil {
			return errors.New("The feed contains an invalid entry.")
		}
		var link string
		for _, l := range entry.Links {
			if l.Rel != "" && l.Rel != "alternate" {
				continue
			}
			ref := l.Href
			if ref == "" {
				ref = l.Text
			}
			if link = photoLink(base, ref); link != "" {
				break
			}
		}
		if link != "" && seen[link] || link == "" && strings.TrimSpace(entry.Title) == "" {
			continue
		}
		seen[link] = true
		row := record()
		field(row, "title", entry.Title, "xml", item+"/title")
		field(row, "href", link, "xml", item+"/link")
		field(row, "price", entry.Price, "xml", item+"/price")
		if entry.Summary != "" {
			field(row, "description", entry.Summary, "xml", item+"/summary")
		} else {
			field(row, "description", entry.Description, "xml", item+"/description")
		}
		if entry.Updated != "" {
			field(row, "updated_at", entry.Updated, "xml", item+"/updated")
		} else {
			field(row, "updated_at", entry.Date, "xml", item+"/pubDate")
		}
		if !noImages {
			image, selector := entry.Image, "image_link"
			if image == "" {
				image, selector = entry.Thumbnail.URL, "thumbnail/@url"
			}
			if image == "" && strings.HasPrefix(entry.Enclosure.Type, "image/") {
				image, selector = entry.Enclosure.URL, "enclosure/@url"
			}
			field(row, "image_url", photoLink(base, image), "xml", item+"/"+selector)
		}
		rows = append(rows, row)
	}
	a.publish(ctx, raw, media, label+" · feed entries", item, rows)
	return nil
}

// Use the heading text as field names only when the rows line up. Ignore
// layout tables, merged cells and nested grids instead of shifting values.
func (a *attempts) table(ctx context.Context, doc *goquery.Document) bool {
	var best []sdk.Record
	var selector string
	doc.Find("table").EachWithBreak(func(n int, t *goquery.Selection) bool {
		if ctx.Err() != nil || n >= 32 {
			return false
		}
		if t.Find("table,[colspan],[rowspan]").Length() != 0 {
			return true
		}
		headers := t.Find("tr").First().ChildrenFiltered("th")
		if headers.Length() < 2 || headers.Length() > 40 {
			return true
		}
		names := make([]string, 0, headers.Length())
		seen := make(map[string]bool)
		headers.EachWithBreak(func(_ int, h *goquery.Selection) bool {
			k := strings.Join(strings.Fields(h.Text()), " ")
			if k == "" || len(k) > 80 || seen[k] {
				return false
			}
			seen[k] = true
			names = append(names, k)
			return true
		})
		if len(names) != headers.Length() {
			return true
		}
		sel := fmt.Sprintf("table[%d] tr", n+1)
		var rows []sdk.Record
		t.Find("tr").Slice(1, goquery.ToEnd).EachWithBreak(func(_ int, tr *goquery.Selection) bool {
			cells := tr.ChildrenFiltered("td")
			if cells.Length() != len(names) || tr.ParentsFiltered("tfoot").Length() != 0 {
				return true
			}
			row := record()
			cells.Each(func(i int, c *goquery.Selection) {
				field(row, names[i], strings.Join(strings.Fields(c.Text()), " "), "table", fmt.Sprintf("%s td:nth-child(%d)", sel, i+1))
			})
			if len(row.Fields) > 0 {
				rows = append(rows, row)
			}
			return len(rows) < maxRecords && ctx.Err() == nil
		})
		if len(rows) > len(best) {
			best, selector = rows, sel
		}
		return len(best) < maxRecords
	})
	if len(best) == 0 {
		return false
	}
	a.emit("attempt", "Reading columns from an HTML table", nil)
	return a.publish(ctx, a.target, "text/html", "HTML table · headers", selector, best)
}
