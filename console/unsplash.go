package main

import (
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"stiletto/internal/guard"
	"stiletto/internal/politeness"
	"stiletto/pkg/sdk"
)

// Scrapes are serialized by server.busy. The credential is never part of
// a URL, an audit record, a web page request, or the dataset download.
type unsplashClient struct {
	key    string
	resume time.Time
}

const unsplashAPI = "https://api.unsplash.com"

var validKey = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)

func apiEndpoint(q photoQuery, page int) string {
	if q.id != "" {
		return unsplashAPI + "/photos/" + url.PathEscape(q.id)
	}
	values := url.Values{"per_page": {"30"}, "page": {fmt.Sprint(page)}}
	if q.words != "" {
		values.Set("query", q.words)
		return unsplashAPI + "/search/photos?" + values.Encode()
	}
	return unsplashAPI + "/photos?" + values.Encode()
}

func (a *attempts) tryUnsplashAPI(ctx context.Context, q photoQuery) bool {
	c := a.server.unsplash
	key := a.job.accessKey
	if key == "" {
		key = c.key
	}
	if key == "" {
		a.emit("info", "Unsplash API key missing · set UNSPLASH_ACCESS_KEY or send X-Unsplash-Access-Key", nil)
		return false
	}
	if !validKey.MatchString(key) {
		a.emit("warn", "Check your Unsplash access key.", nil)
		return false
	}
	if time.Now().Before(c.resume) {
		a.emit("warn", "The Unsplash API requested a pause.", nil)
		return false
	}
	seen := map[string]bool{}
	for page := 1; page <= a.job.Pages; page++ {
		if ctx.Err() != nil {
			break
		}
		if page > 1 && politeness.Wait(ctx, time.Second) != nil {
			break
		}
		raw := apiEndpoint(q, page)
		a.emit("attempt", fmt.Sprintf("Unsplash API · page %d", page), nil)
		req := sdk.Request{Task: sdk.Task{Kind: "api", URL: raw}, Header: http.Header{
			"Authorization": {"Client-ID " + key}, "Accept-Version": {"v1"}, "Accept": {"application/json"},
		}, MaxBytes: 4 << 20}
		res, err := a.request(ctx, req)
		if err != nil {
			a.emit("warn", "The Unsplash API did not respond.", nil)
			break
		}
		remaining := res.Header.Get("X-Ratelimit-Remaining")
		if res.Status == 429 || remaining == "0" {
			wait := guard.RetryAfter(res.Header.Get("Retry-After"), time.Now())
			if wait == 0 {
				wait = time.Hour
			}
			c.resume = time.Now().Add(wait)
		}
		ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
		switch {
		case res.Status == 429 || remaining == "0" && res.Status != 200:
			a.emit("warn", "The Unsplash API quota is exhausted.", nil)
		case res.Status == 401 || res.Status == 403:
			a.emit("warn", "The API denied access. Check your Unsplash access key.", nil)
		case res.Status != 200 || ct != "application/json" || excluded(res.Header.Get("X-Robots-Tag")) || guard.Detect(res.Status, res.Header, res.Body).Tier <= 2:
			a.emit("warn", fmt.Sprintf("Unsplash API · unusable response (HTTP %d)", res.Status), nil)
		default:
			var list []unsplashPhoto
			var totalPages int
			switch {
			case q.id != "":
				var p unsplashPhoto
				if json.Unmarshal(res.Body, &p) == nil && p.ID == q.id {
					list = []unsplashPhoto{p}
				}
			case q.words != "":
				var result struct {
					Results []unsplashPhoto
					Pages   int `json:"total_pages"`
				}
				if json.Unmarshal(res.Body, &result) == nil {
					list, totalPages = result.Results, result.Pages
				}
			default:
				if json.Unmarshal(res.Body, &list) != nil {
					list = nil
				}
			}
			var rows []sdk.Record
			for _, p := range list {
				if seen[p.ID] || p.ID == "" || p.URLs.Regular == "" {
					continue
				}
				seen[p.ID] = true
				rows = append(rows, p.row(a.job.Mode))
				if len(rows) == 30 {
					break
				}
			}
			if len(rows) == 0 {
				if a.total == 0 {
					a.emit("warn", "The API returned no photos.", nil)
				}
				break
			}
			selector := "photos"
			if q.words != "" {
				selector = "results[]"
			}
			a.publish(ctx, raw, "application/json", "Unsplash · official API", selector, rows)
			if remaining == "0" {
				a.emit("warn", "The Unsplash API quota is exhausted.", nil)
				break
			}
			if q.id == "" && len(list) == 30 && (totalPages == 0 || page < totalPages) {
				continue
			}
		}
		break
	}
	return a.total > 0
}

type unsplashPhoto struct {
	ID, Description, Color                 string
	Alt                                    string `json:"alt_description"`
	Created                                string `json:"created_at"`
	Updated                                string `json:"updated_at"`
	Width, Height, Likes, Views, Downloads json.Number
	URLs                                   struct{ Regular, Small, Full, Raw string }
	Links                                  struct{ HTML string }
	User                                   struct {
		Name, Username string
		Links          struct{ HTML string }
	}
	Exif struct {
		Make, Model, Aperture string
		ISO                   json.Number
		Exposure              string `json:"exposure_time"`
		Focal                 string `json:"focal_length"`
	}
	Location struct{ Name, City, Country string }
	Tags     []struct{ Title string }
}

func (p unsplashPhoto) row(mode string) sdk.Record {
	row := record()
	add := func(k, v, path string) { field(row, k, v, "json", path) }
	page := p.Links.HTML
	if page == "" {
		page = "https://unsplash.com/photos/" + url.PathEscape(p.ID)
	}
	add("photo_id", p.ID, "id")
	add("user_name", p.User.Name, "user.name")
	add("user_username", p.User.Username, "user.username")
	add("user_profile_url", p.User.Links.HTML, "user.links.html")
	field(row, "source", "Unsplash API", "api", "api.unsplash.com")
	if mode == "links" {
		add("href", page, "links.html")
		add("text", p.Alt, "alt_description")
		return row
	}
	add("page_url", page, "links.html")
	add("image_url", p.URLs.Regular, "urls.regular")
	add("image_full", p.URLs.Full, "urls.full")
	add("description", p.Description, "description")
	add("alt", p.Alt, "alt_description")
	add("color", p.Color, "color")
	add("width", string(p.Width), "width")
	add("height", string(p.Height), "height")
	add("likes", string(p.Likes), "likes")
	add("views", string(p.Views), "views")
	add("downloads", string(p.Downloads), "downloads")
	add("created_at", p.Created, "created_at")
	add("updated_at", p.Updated, "updated_at")
	add("location", p.Location.Name, "location.name")
	add("city", p.Location.City, "location.city")
	add("country", p.Location.Country, "location.country")
	add("exif_camera_make", p.Exif.Make, "exif.make")
	add("exif_camera_model", p.Exif.Model, "exif.model")
	add("exif_iso", string(p.Exif.ISO), "exif.iso")
	add("exif_aperture_value", p.Exif.Aperture, "exif.aperture")
	add("exif_exposure_time", p.Exif.Exposure, "exif.exposure_time")
	add("exif_focal_length", p.Exif.Focal, "exif.focal_length")
	var tags []string
	for _, tag := range p.Tags {
		if tag.Title != "" {
			tags = append(tags, tag.Title)
		}
	}
	add("tags", strings.Join(tags, " | "), "tags[].title")
	return row
}
