package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"stiletto/pkg/sdk"
)

func zaraPage(u *url.URL) bool {
	return u.Scheme == "https" && (u.Host == "www.zara.com" || u.Host == "zara.com") &&
		(u.Path == "/" || u.Path == "/us/en" || strings.HasPrefix(u.Path, "/us/en/"))
}

var numericID = regexp.MustCompile(`^[0-9]{1,18}$`)

type zaraAsset struct {
	Type, URL string
	ExtraInfo struct{ DeliveryURL string }
}

// Color codes may be quoted with leading zeroes, unlike numeric product IDs.
type catalogID string

func (id *catalogID) UnmarshalJSON(b []byte) error {
	if b[0] == '"' {
		return json.Unmarshal(b, (*string)(id))
	}
	if numericID.Match(b) {
		*id = catalogID(b)
	}
	return nil
}

type zaraItem struct {
	ID, ProductID                         catalogID
	Name, Kind                            string
	Price                                 *json.Number
	PriceUnavailable, IsBannerWithoutLink bool
	Xmedia                                []zaraAsset
	Detail                                struct{ Colors []zaraItem }
}

func (a *attempts) zaraJSON(ctx context.Context, raw string, body []byte) bool {
	u, e := url.Parse(raw)
	if e != nil || !zaraPage(u) || !strings.HasPrefix(u.Path, "/us/en/") {
		return false
	}
	var response struct {
		ProductGroups []struct {
			Elements []struct{ CommercialComponents []zaraItem }
		}
	}
	if json.Unmarshal(body, &response) != nil {
		return false
	}
	var rows []sdk.Record
	seen := map[string]bool{}
	const selector = "productGroups[].elements[].commercialComponents[]"
groups:
	for _, group := range response.ProductGroups {
		for _, element := range group.Elements {
			for _, p := range element.CommercialComponents {
				if ctx.Err() != nil {
					return false
				}
				if p.Kind == "Marketing" || p.IsBannerWithoutLink {
					continue
				}
				colors := p.Detail.Colors
				if len(colors) == 0 {
					colors = []zaraItem{{}}
				}
				for _, color := range colors {
					id := color.ProductID
					if id == "" {
						id = p.ID
					}
					key := string(id) + "|" + string(color.ID)
					if id == "" || seen[key] {
						continue
					}
					seen[key] = true
					row := record()
					field(row, "title", p.Name, "json", "name")
					field(row, "product_id", string(id), "json", "detail.colors[].productId / id")
					field(row, "color", color.Name, "json", "detail.colors[].name")
					price := color.Price
					if price == nil {
						price = p.Price
					}
					if price != nil && !p.PriceUnavailable && !color.PriceUnavailable {
						if cents, err := price.Int64(); err == nil && cents >= 0 {
							field(row, "price", fmt.Sprintf("%d.%02d", cents/100, cents%100), "json", "price / 100")
							field(row, "currency", "USD", "market", "us/en")
						}
					}
					for _, image := range append(color.Xmedia, p.Xmedia...) {
						if image.Type != "" && image.Type != "image" {
							continue
						}
						link := image.URL
						if link == "" {
							link = image.ExtraInfo.DeliveryURL
						}
						if strings.HasPrefix(link, "https://") {
							field(row, "image_url", strings.ReplaceAll(link, "{width}", "1920"), "json", "xmedia[].url")
							break
						}
					}
					rows = append(rows, row)
					if len(rows) == maxRecords {
						break groups
					}
				}
			}
		}
	}
	return a.publish(ctx, raw, "application/json", "Zara · products by color", selector, rows)
}
