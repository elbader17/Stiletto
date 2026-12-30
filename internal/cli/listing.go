package cli

import (
	"context"
	"errors"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"stiletto/internal/extract"
	"stiletto/internal/frontier"
	"stiletto/internal/spec"
)

const headings = "h2,h3,h4,h5,h6,h1,[itemprop=name],.product-title,.product-name"
const prices = "[itemprop=price],.price,.price_color,.product-price,[data-price]"

// Compare repeated containers using their own headings and product signals.
// Requiring exactly one heading keeps a list wrapper from winning over its rows.
func listingSelector(doc *goquery.Document) string {
	candidates := []string{"article", "[itemtype$='/Product']", "[itemtype$='/Book']", "[role=listitem]", "li"}
	seen := map[string]bool{}
	doc.Find("article[class],li[class],div[class],section[class]").EachWithBreak(func(_ int, node *goquery.Selection) bool {
		for _, c := range strings.Fields(node.AttrOr("class", "")) {
			if len(c) > 64 || !cssWord.MatchString(c) {
				continue
			}
			lower := strings.ToLower(c)
			if !strings.Contains(lower, "item") && !strings.Contains(lower, "product") && !strings.Contains(lower, "card") && goquery.NodeName(node) != "article" {
				continue
			}
			sel := goquery.NodeName(node) + "." + c
			if !seen[sel] && len(candidates) < 32 {
				seen[sel] = true
				candidates = append(candidates, sel)
			}
		}
		return len(candidates) < 32
	})
	best, score := "", 0
	for _, sel := range candidates {
		nodes := doc.Find(sel)
		if nodes.Length() == 0 || nodes.Length() == 1 && sel != "article" {
			continue
		}
		n, signals := 0, 0
		nodes.Each(func(_ int, row *goquery.Selection) {
			if row.ParentsFiltered("nav,header,footer").Length() != 0 {
				return
			}
			h := row.Find(headings)
			// A heading may contain a nested itemprop=name.
			if h.Length() == 0 || strings.TrimSpace(h.First().Text()) == "" || row.Find("h1,h2,h3,h4,h5,h6").Length() > 1 {
				return
			}
			n++
			if row.Find(prices).Length() > 0 {
				signals += 3
			}
			if row.Find("img[src],img[srcset]").Length() > 0 {
				signals++
			}
			if row.Find("a[href]").Length() > 0 {
				signals++
			}
		})
		if n != nodes.Length() || sel != "article" && signals < n {
			continue
		}
		if rank := n + signals; rank > score {
			best, score = sel, rank
		}
	}
	return best
}

func inferHTML(ctx context.Context, s *spec.Spec, doc *goquery.Document, body []byte, media, robots string, tags map[string]bool) error {
	s.Fields = map[string]spec.Field{"title": {Sources: []spec.Field{{JSONLD: "$.name"}, {Meta: "og:title"}, {CSS: "h1"}, {CSS: "title"}}}}
	s.Items = listingSelector(doc)
	rows := doc.Selection
	if s.Items != "" {
		rows = doc.Find(s.Items)
		var titles, links []spec.Field
		for _, heading := range strings.Split(headings, ",") {
			if rows.Find(heading).Length() == 0 {
				continue
			}
			anchor := heading + " a"
			if rows.Find(anchor+"[title]").Length() > 0 {
				titles = append(titles, spec.Field{CSS: anchor + "[title]", Attr: "title"})
			}
			titles = append(titles, spec.Field{CSS: heading})
			if rows.Find(anchor+"[href]").Length() > 0 {
				links = append(links, spec.Field{CSS: anchor + "[href]", Attr: "href"})
			}
		}
		s.Fields["title"] = spec.Field{Sources: titles}
		if len(links) > 0 {
			s.Fields["product_url"] = spec.Field{Type: "url", Sources: links}
		}
		if rows.Find(prices).Length() > 0 {
			s.Fields["price"] = spec.Field{Type: "currency", Sources: []spec.Field{
				{CSS: "[itemprop=price][content]", Attr: "content"}, {CSS: "[data-price]", Attr: "data-price"}, {CSS: prices},
			}}
		}
		if rows.Find(".availability,[itemprop=availability]").Length() > 0 {
			s.Fields["availability"] = spec.Field{CSS: ".availability,[itemprop=availability]"}
		}
	}
	if rows.Find("img[src],img[srcset],meta[property='og:image'],script[type='application/ld+json']").Length() > 0 {
		s.Fields["image_url"] = spec.Field{Type: "url", Sources: []spec.Field{{JSONLD: "$.image"}, {Meta: "og:image"}, {CSS: "img[srcset]", Attr: "srcset"}, {CSS: "img[src]", Attr: "src"}}}
	}
	if !tags["nofollow"] {
		base := extract.DocumentBase(s.Seeds[0], doc)
		for _, sel := range []string{"a[rel~=next]", "li.next a[href]", "a.next[href]", "a[aria-label='Next']"} {
			a := doc.Find(sel)
			if a.Length() != 1 || extract.Directives(a.AttrOr("rel", ""))["nofollow"] {
				continue
			}
			href := strings.TrimSpace(a.AttrOr("href", ""))
			u, err := frontier.Normalize(base, href)
			if err == nil && href != "" && u != s.Seeds[0] && s.Allowed().Allows(u) {
				s.Follow = sel
				break
			}
		}
	}
	if s.Items == "" {
		return nil
	}
	// Check inferred types with the real extractor. Keep unusual price formats
	// as text and discard unusable links rather than producing a broken draft.
	for _, name := range []string{"price", "product_url", "image_url"} {
		field, ok := s.Fields[name]
		if !ok {
			continue
		}
		probe := *s
		probe.Key = nil
		probe.Fields = map[string]spec.Field{name: field}
		x, err := extract.Compile(probe)
		if err != nil {
			return err
		}
		sample, err := x.ExtractContext(ctx, s.Seeds[0], body, media, robots)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, extract.ErrSampleLimit) {
			return err
		}
		if err != nil {
			if name == "price" {
				field.Type = "string"
				s.Fields[name] = field
			} else {
				delete(s.Fields, name)
			}
			continue
		}
		if name == "product_url" && len(sample.Records) == rows.Length() {
			unique := map[string]bool{}
			for _, r := range sample.Records {
				if u, ok := r.Fields[name].(string); ok && u != "" {
					unique[u] = true
				}
			}
			if len(unique) == rows.Length() {
				s.Key = []string{name}
			}
		}
	}
	return nil
}
