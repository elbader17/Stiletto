package main

import (
	"bytes"
	"context"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
	"stiletto/pkg/sdk"
)

// Only describe structures from the already validated document. Labels are
// hints for the model, never selectors to execute or URLs to follow.
func elementHint(s *goquery.Selection) string {
	tag := goquery.NodeName(s)
	for _, class := range strings.Fields(s.AttrOr("class", "")) {
		if len(class) <= 32 && visibleColumn(class) {
			return tag + "." + class
		}
	}
	return tag
}

func elementRow(base *url.URL, root *goquery.Selection) sdk.Record {
	row := record()
	row.URL = base.String()
	seen := map[string]int{}
	root.Find("*").AddSelection(root).EachWithBreak(func(i int, s *goquery.Selection) bool {
		if i >= 64 || len(row.Fields) >= 24 {
			return false
		}
		hint := elementHint(s)
		if !visibleColumn(hint) {
			return true
		}
		seen[hint]++
		if seen[hint] > 1 {
			hint += "[" + strconv.Itoa(seen[hint]) + "]"
		}
		var parts []string
		for n := s.Get(0).FirstChild; n != nil; n = n.NextSibling {
			if n.Type == html.TextNode {
				parts = append(parts, n.Data)
			}
		}
		if value := strings.Join(strings.Fields(strings.Join(parts, " ")), " "); len(value) <= 4096 {
			field(row, hint, value, "css", hint)
		}
		for _, attr := range []string{"href", "src", "data-src", "alt", "data-price", "datetime", "content"} {
			v, ok := s.Attr(attr)
			if !ok || len(v) > 4096 {
				continue
			}
			if attr == "href" || attr == "src" || attr == "data-src" {
				v = photoLink(base, v)
			}
			if strings.TrimSpace(v) == "" {
				continue
			}
			col := hint + " @" + attr
			row.Fields[col] = v
			row.Provenance[col] = sdk.Evidence{Source: "css", Selector: hint, Attr: attr}
		}
		return true
	})
	return row
}

func htmlGroups(ctx context.Context, raw string, body []byte) []columnGroup {
	base, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	doc.Find("script,style,noscript,nav,footer,form,template,svg,iframe,button,input,textarea,select,[hidden],[aria-hidden=true]").Remove()
	var groups []columnGroup
	remaining := 2 * maxRecords
	doc.Find("body,main,section,aside,article,div,ul,ol,tbody,dl").EachWithBreak(func(i int, parent *goquery.Selection) bool {
		if i >= 512 || ctx.Err() != nil || remaining <= 0 || len(groups) >= 12 {
			return false
		}
		byHint := map[string][]*goquery.Selection{}
		var order []string
		parent.ChildrenFiltered("div,li,article,section,tr,figure,a,dd").Each(func(_ int, child *goquery.Selection) {
			key := elementHint(child)
			if len(byHint[key]) == 0 {
				order = append(order, key)
			}
			if len(byHint[key]) < maxRecords {
				byHint[key] = append(byHint[key], child)
			}
		})
		for _, hint := range order {
			items := byHint[hint]
			if len(items) < 2 || !visibleColumn(hint) {
				continue
			}
			var rows []sdk.Record
			for _, s := range items {
				if remaining <= 0 || ctx.Err() != nil {
					break
				}
				remaining--
				row := elementRow(base, s)
				if len(row.Fields) > 0 {
					rows = append(rows, row)
				}
			}
			if len(rows) < 2 {
				continue
			}
			if group := existingGroup(rows); len(group) > 0 && len(group[0].Columns) >= 2 {
				group[0].Label = hint
				groups = append(groups, group[0])
				if len(groups) >= 12 {
					return false
				}
			}
		}
		return true
	})
	sortGroups(groups)
	return groups[:min(5, len(groups))]
}

func (a *attempts) adaptHTML(ctx context.Context, raw string, body []byte, rows []sdk.Record, selector string, noImages bool) ([]sdk.Record, string, bool) {
	if !a.hasBrain() || noImages {
		return nil, "", false
	}
	strong := len(rows) > 0 && (selector != "" || rows[0].Fields["price"] != nil)
	if strong && !a.scanRecords() {
		return nil, "", false
	}
	var groups []columnGroup
	if !titleOnly(rows) && a.scanRecords() && (strong || a.job.Goal != "" || len(rows) > 1) {
		groups = existingGroup(rows)
	}
	groups = append(groups, htmlGroups(ctx, raw, body)...)
	return a.adapt(ctx, raw, groups)
}
