package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"mime"
	"net/url"
	"strings"

	"stiletto/internal/extract"
	"stiletto/internal/frontier"
	"stiletto/internal/guard"
	"stiletto/internal/politeness"
	"stiletto/pkg/sdk"
)

const maxSitemapBytes = 16 << 20

var errMap = errors.New("The sitemap does not contain valid public XML.")

func (a *attempts) sitemap(ctx context.Context, index string, g *politeness.Gateway) error {
	target, _ := url.Parse(a.target)
	q, _ := photoTarget(target)
	queue := []string{index}
	// One index and at most one map per page in the selected budget.
	for i := 0; i < len(queue); i++ {
		raw := queue[i]
		a.emit("info", "Reading "+raw, nil)
		r := sdk.Request{Task: sdk.Task{URL: raw, Kind: "sitemap"}}
		res, err := g.Fetch(ctx, r)
		if err != nil {
			return err
		}
		body, err := mapBody(r, res)
		if err != nil {
			return err
		}
		rules := extract.Directives(strings.Join(res.Header.Values("X-Robots-Tag"), ","))
		dec := xml.NewDecoder(bytes.NewReader(body))
		root := ""
		var rows []sdk.Record
		seen := map[string]bool{}
		for len(rows) < maxRecords {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			token, e := dec.Token()
			if e == io.EOF && root != "" {
				break
			}
			if e != nil {
				return errMap
			}
			el, ok := token.(xml.StartElement)
			if !ok {
				continue
			}
			if root == "" {
				root = el.Name.Local
				if root != "urlset" && (i != 0 || root != "sitemapindex") {
					return errMap
				}
				continue
			}
			if root == "sitemapindex" && el.Name.Local == "sitemap" {
				if rules["nofollow"] {
					break
				}
				var child struct {
					Loc string `xml:"loc"`
				}
				if dec.DecodeElement(&child, &el) != nil {
					return errMap
				}
				link, e := frontier.Normalize(raw, child.Loc)
				if e != nil || seen[link] || link == index || frontier.Origin(link) != frontier.Origin(index) {
					continue
				}
				if q.locale != "" && !strings.HasPrefix(link, index[:strings.LastIndex(index, "/")+1]) {
					continue
				}
				seen[link] = true
				queue = append(queue, link)
				if len(queue) > a.job.Pages {
					break
				}
				continue
			}
			if root != "urlset" || el.Name.Local != "url" {
				if dec.Skip() != nil {
					return errMap
				}
				continue
			}
			var entry struct {
				Page  string `xml:"loc"`
				Date  string `xml:"lastmod"`
				Image struct {
					URL     string `xml:"loc"`
					Caption string `xml:"caption"`
					License string `xml:"license"`
				} `xml:"image"`
			}
			if dec.DecodeElement(&entry, &el) != nil {
				return errMap
			}
			page, e := frontier.Normalize("", entry.Page)
			if e != nil || frontier.Origin(page) != frontier.Origin(a.target) || seen[page] {
				continue
			}
			if a.noImages || rules["noimageindex"] {
				entry.Image.URL = ""
			}
			if a.job.Mode == "images" && entry.Image.URL == "" {
				continue
			}
			if q.locale == "" && !matchesTarget(target, page) {
				continue
			}
			seen[page] = true
			row := record()
			if q.locale != "" {
				u, _ := url.Parse(page)
				dest, valid := photoTarget(u)
				if !valid || dest.id == "" || dest.locale != q.locale || !q.matches(dest.id, u.Path, entry.Image.Caption) || entry.Image.URL == "" {
					continue
				}
				a.photoRow(row, page, entry.Image.URL, entry.Image.Caption)
				if a.job.Mode == "auto" {
					field(row, "photo_id", dest.id, "xml", "url/loc")
					field(row, "license", entry.Image.License, "xml", "image:license")
				}
			} else if a.job.Mode != "auto" {
				a.photoRow(row, page, entry.Image.URL, entry.Image.Caption)
			} else {
				field(row, "href", page, "xml", "url/loc")
				field(row, "image_url", entry.Image.URL, "xml", "image:loc")
				field(row, "description", entry.Image.Caption, "xml", "image:caption")
			}
			field(row, "updated_at", entry.Date, "xml", "url/lastmod")
			rows = append(rows, row)
		}
		if a.publish(ctx, raw, "application/xml", "Sitemap · XML", "urlset > url", rows) {
			return ctx.Err()
		}
	}
	return ctx.Err()
}

func mapBody(r sdk.Request, res sdk.Response) ([]byte, error) {
	if res.Status != 200 {
		return nil, errMap
	}
	if excluded(strings.Join(res.Header.Values("X-Robots-Tag"), ",")) {
		return nil, errWithdrawn
	}
	if bytes.HasPrefix(res.Body, []byte{0x1f, 0x8b}) {
		gz, e := gzip.NewReader(bytes.NewReader(res.Body))
		if e != nil {
			return nil, errMap
		}
		defer gz.Close()
		const limit = 52 << 20
		data, e := io.ReadAll(io.LimitReader(gz, limit+1))
		if e != nil || len(data) > limit {
			return nil, errMap
		}
		res.Body = data
		if guard.Detect(res.Status, res.Header, data).Tier <= 2 {
			return nil, sdk.ErrBlocked
		}
		res.Header = res.Header.Clone()
		res.Header.Set("Content-Type", "application/xml")
	}
	ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if ct != "application/xml" && ct != "text/xml" && ct != "text/plain" {
		return nil, errMap
	}
	if _, e := politeness.ValidatePublic(r, res); e != nil {
		return nil, e
	}
	return res.Body, nil
}
