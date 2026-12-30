package main

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
	"stiletto/pkg/sdk"
)

type photoQuery struct{ locale, words, id string }

func photoTarget(u *url.URL) (photoQuery, bool) {
	if u.Scheme != "https" || (u.Host != "unsplash.com" && u.Host != "www.unsplash.com") {
		return photoQuery{}, false
	}
	path := strings.Trim(u.Path, "/")
	q := photoQuery{locale: "en"}
	for _, lang := range []string{"es", "en"} {
		if path == lang || strings.HasPrefix(path, lang+"/") {
			q.locale = lang
			path = strings.TrimPrefix(strings.TrimPrefix(path, lang), "/")
			break
		}
	}
	parts := strings.Split(path, "/")
	switch {
	case path == "" || path == "photos" || path == "fotos":
		q.words = words(u.Query().Get("query"))
		if u.RawQuery != "" && q.words == "" {
			return photoQuery{}, false
		}
	case len(parts) == 3 && parts[0] == "s" && (parts[1] == "photos" || parts[1] == "fotos"):
		q.words = words(parts[2])
		if q.words == "" {
			return photoQuery{}, false
		}
	case len(parts) == 2 && (parts[0] == "photos" || parts[0] == "fotos"):
		q.id = photoID(parts[1])
		if q.id == "" {
			return photoQuery{}, false
		}
	default:
		return photoQuery{}, false
	}
	return q, true
}

var idSuffix = regexp.MustCompile(`(?:^|-)([A-Za-z0-9_-]{11})$`)

func photoID(path string) string {
	if m := idSuffix.FindStringSubmatch(path); m != nil {
		return m[1]
	}
	return ""
}

func words(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case !unicode.Is(unicode.Mn, r):
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func (q photoQuery) matches(id string, text ...string) bool {
	if q.id != "" {
		return id == q.id
	}
	if q.words == "" {
		return true
	}
	data := " " + words(strings.Join(text, " ")) + " "
	for _, w := range strings.Fields(q.words) {
		if !strings.Contains(data, " "+w+" ") {
			return false
		}
	}
	return true
}

func (a *attempts) photoRow(row sdk.Record, page, image, caption string) {
	const source, linkPath, imagePath, captionPath = "xml", "url/loc", "image:loc", "image:caption"
	switch a.job.Mode {
	case "links":
		field(row, "href", page, source, linkPath)
		field(row, "text", caption, source, captionPath)
	case "images":
		field(row, "image_url", image, source, imagePath)
		field(row, "alt", caption, source, captionPath)
	default:
		field(row, "page_url", page, source, linkPath)
		field(row, "image_url", image, source, imagePath)
		field(row, "description", caption, source, captionPath)
	}
}
