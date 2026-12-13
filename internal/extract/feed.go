package extract

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"stiletto/pkg/sdk"
	"strings"
)

// Sources reads only documented sitemap, RSS and Atom entry points.
func Sources(kind string, body []byte) ([]sdk.Task, error) {
	dec := xml.NewDecoder(bytes.NewReader(body))
	var stack []string
	var tasks []sdk.Task
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch el := tok.(type) {
		case xml.StartElement:
			name := el.Name.Local
			if len(stack) == 0 {
				if kind == "sitemap" && name != "sitemapindex" && name != "urlset" {
					return nil, fmt.Errorf("unexpected sitemap root %q", name)
				}
				if kind == "feed" && name != "rss" && name != "feed" && name != "RDF" {
					return nil, fmt.Errorf("unexpected feed root %q", name)
				}
			}
			parent := ""
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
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
				if strings.TrimSpace(value) != "" {
					tasks = append(tasks, sdk.Task{URL: strings.TrimSpace(value), Kind: k})
				}
				continue
			}
			if kind == "feed" && name == "link" && parent == "entry" {
				var href, rel string
				for _, a := range el.Attr {
					switch a.Name.Local {
					case "href":
						href = a.Value
					case "rel":
						rel = a.Value
					}
				}
				if href != "" && (rel == "" || rel == "alternate") {
					tasks = append(tasks, sdk.Task{URL: href, Kind: "page"})
				}
			}
			stack = append(stack, name)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		}
	}
	return tasks, nil
}
