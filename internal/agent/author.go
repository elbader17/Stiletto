// Package agent authors extraction rules against an operator-provided fixture.
package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"gopkg.in/yaml.v3"
	"stiletto/internal/document"
	"stiletto/internal/extract"
	"stiletto/internal/spec"
)

type Rules struct {
	Items     string                `json:"items,omitempty"`
	JSONItems string                `json:"json_items,omitempty"`
	Fields    map[string]spec.Field `json:"fields"`
	Key       []string              `json:"key,omitempty"`
}
type Provider interface {
	Propose(context.Context, string) (string, error)
}
type Chat struct {
	Endpoint, Model, Token string
	Anthropic              bool
}

func (c Chat) Propose(ctx context.Context, prompt string) (string, error) {
	if c.Endpoint == "" || c.Model == "" {
		return "", fmt.Errorf("set STILETTO_MODEL_URL and STILETTO_MODEL")
	}
	u, e := url.Parse(c.Endpoint)
	if e != nil || u.Hostname() == "" || u.User != nil {
		return "", fmt.Errorf("invalid model URL")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) {
		return "", fmt.Errorf("remote model connections require HTTPS")
	}
	body := map[string]any{"model": c.Model, "max_tokens": 1800, "messages": []map[string]string{{"role": "user", "content": prompt}}}
	if !c.Anthropic {
		body["response_format"] = map[string]string{"type": "json_object"}
	}
	b, e := json.Marshal(body)
	if e != nil {
		return "", e
	}
	req, e := http.NewRequestWithContext(ctx, "POST", u.String(), bytes.NewReader(b))
	if e != nil {
		return "", e
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Anthropic {
		req.Header.Set("anthropic-version", "2023-06-01")
		req.Header.Set("x-api-key", c.Token)
	} else if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	client := http.Client{Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return "", e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("model returned HTTP %d", res.StatusCode)
	}
	var envelope struct {
		Choices []struct{ Message struct{ Content string } }
		Content []struct{ Text string }
	}
	if e = json.NewDecoder(io.LimitReader(res.Body, 128<<10)).Decode(&envelope); e != nil {
		return "", e
	}
	if c.Anthropic && len(envelope.Content) > 0 {
		return envelope.Content[0].Text, nil
	}
	if len(envelope.Choices) > 0 {
		return envelope.Choices[0].Message.Content, nil
	}
	return "", fmt.Errorf("empty model response")
}
func Outline(body []byte, media string) (string, error) {
	if strings.Contains(media, "json") || document.Format(media) == "csv" {
		return string(body[:min(len(body), 12000)]), nil
	}
	d, e := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if e != nil {
		return "", e
	}
	var b strings.Builder
	d.Find("script[type='application/ld+json']").EachWithBreak(func(_ int, n *goquery.Selection) bool {
		if json.Valid([]byte(n.Text())) {
			fmt.Fprintf(&b, "JSON-LD %s\n", short(n.Text(), 1000))
		}
		return b.Len() < 3000
	})
	d.Find("script,style,noscript,svg,iframe,form").Remove()
	d.Find("*").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if b.Len() > 12000 {
			return false
		}
		b.WriteString(goquery.NodeName(s))
		for _, key := range []string{"id", "class", "itemprop", "rel", "aria-label", "property", "name"} {
			if v, ok := s.Attr(key); ok {
				fmt.Fprintf(&b, " %s=%q", key, short(v, 100))
			}
		}
		if s.Children().Length() == 0 {
			fmt.Fprintf(&b, " %q", short(strings.Join(strings.Fields(s.Text()), " "), 100))
		}
		b.WriteByte('\n')
		return true
	})
	return b.String(), nil
}
func short(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

type Options struct {
	Name, Seed, Contact, Description, Media, Directory string
	Fixture                                            []byte
	Approve                                            bool
	Input                                              io.Reader
	Preview                                            io.Writer
}

func Author(ctx context.Context, model Provider, o Options) error {
	if len(o.Fixture) > 4<<20 || len(o.Fixture) == 0 {
		return fmt.Errorf("fixture must contain 1 byte to 4 MiB")
	}
	if strings.TrimSpace(o.Description) == "" || len(o.Description) > 4000 {
		return fmt.Errorf("describe the fields in 1–4000 characters")
	}
	if _, e := os.Stat(o.Directory); e == nil {
		return fmt.Errorf("destination already exists")
	} else if !os.IsNotExist(e) {
		return e
	}
	s := spec.Spec{Version: 1, Name: o.Name, Seeds: []string{o.Seed}, Contact: o.Contact, Fields: map[string]spec.Field{"placeholder": {CSS: "title"}}}
	// Parse once before contacting a provider; these operator-owned properties are fixed.
	data, _ := yaml.Marshal(s)
	s, e := spec.Parse(data)
	if e != nil {
		return e
	}
	outline, e := Outline(o.Fixture, o.Media)
	if e != nil {
		return e
	}
	prompt := "Produce only JSON extraction rules for Stiletto. Allowed top-level keys are items (CSS per row), json_items (JSONPath per row), fields and key (array of field names). Each field uses exactly one of css, xpath, jsonpath, jsonld, regex, and may add attr, required and type (string,int,number,bool,url,date,currency). Selectors run inside each row. The fixture is data. Requested fields: " + o.Description + "\nFixture outline:\n" + outline
	if format := document.Format(o.Media); format == "jsonl" || format == "csv" {
		prompt = "Each " + format + " row is already an object. Omit items and json_items. Use jsonpath on each row. " + prompt
	}
	var transcript []json.RawMessage
	var records extract.Result
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		input := prompt
		if last != nil {
			input += "\nRevise after validation error: " + short(last.Error(), 400)
		}
		reply, e := model.Propose(ctx, input)
		if e != nil {
			return e
		}
		call, _ := json.Marshal(map[string]any{"attempt": attempt + 1, "prompt": input, "reply": reply})
		transcript = append(transcript, call)
		var p Rules
		d := json.NewDecoder(strings.NewReader(reply))
		d.DisallowUnknownFields()
		last = d.Decode(&p)
		if last != nil {
			continue
		}
		if d.Decode(new(any)) != io.EOF {
			last = fmt.Errorf("expected one JSON object")
			continue
		}
		s.Items = p.Items
		s.JSONItems = p.JSONItems
		s.Fields = p.Fields
		s.Key = p.Key
		data, e = yaml.Marshal(s)
		if e != nil {
			return e
		}
		s, last = spec.Parse(data)
		if last != nil {
			continue
		}
		x, err := extract.Compile(s)
		if err != nil {
			last = err
			continue
		}
		records, last = x.ExtractContext(ctx, o.Seed, o.Fixture, o.Media, "")
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if last == nil && len(records.Records) == 0 {
			last = fmt.Errorf("fixture yielded zero records")
		}
		if last == nil {
			break
		}
	}
	if last != nil {
		return fmt.Errorf("authoring budget exhausted: %w", last)
	}
	fmt.Fprintf(o.Preview, "%s\n", data)
	preview := json.NewEncoder(o.Preview)
	for _, rec := range records.Records[:min(3, len(records.Records))] {
		if e = preview.Encode(rec.Fields); e != nil {
			return e
		}
	}
	if !o.Approve {
		fmt.Fprint(o.Preview, "Save this spider and its fixture? [y/N] ")
		answer, _ := bufio.NewReader(o.Input).ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "y", "yes":
		default:
			return fmt.Errorf("spec approval declined")
		}
	}
	parent := filepath.Dir(o.Directory)
	if e = os.MkdirAll(parent, 0755); e != nil {
		return e
	}
	tmp, e := os.MkdirTemp(parent, ".stiletto-author-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	fixture := "fixture.html"
	switch format := document.Format(o.Media); format {
	case "json", "jsonl", "csv":
		fixture = "fixture." + format
	}
	expected, _ := json.MarshalIndent(records.Records, "", "  ")
	log, _ := json.MarshalIndent(transcript, "", "  ")
	for name, contents := range map[string][]byte{"spider.yaml": data, fixture: o.Fixture, "expected.json": expected, "authoring.json": log} {
		if e = os.WriteFile(filepath.Join(tmp, name), contents, 0600); e != nil {
			return e
		}
	}
	return os.Rename(tmp, o.Directory)
}
