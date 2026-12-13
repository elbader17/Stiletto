package spec

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/mail"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"
	"stiletto/internal/frontier"
)

type Spec struct {
	Hosts      map[string]HostPolicy `yaml:"hosts,omitempty" json:"hosts,omitempty"`
	Egress     map[string]Exit       `yaml:"egress,omitempty" json:"egress,omitempty"`
	API        map[string]APIAccess  `yaml:"api_access,omitempty" json:"api_access,omitempty"`
	Version    int                   `yaml:"version" json:"version"`
	Name       string                `yaml:"name" json:"name"`
	Contact    string                `yaml:"contact" json:"contact"`
	Seeds      []string              `yaml:"seeds" json:"seeds"`
	Scope      map[string][]string   `yaml:"scope,omitempty" json:"scope,omitempty"`
	Sitemaps   []string              `yaml:"sitemaps,omitempty" json:"sitemaps,omitempty"`
	Feeds      []string              `yaml:"feeds,omitempty" json:"feeds,omitempty"`
	Follow     string                `yaml:"follow,omitempty" json:"follow,omitempty"`
	Items      string                `yaml:"items,omitempty" json:"items,omitempty"`
	JSONItems  string                `yaml:"json_items,omitempty" json:"json_items,omitempty"`
	Fields     map[string]Field      `yaml:"fields" json:"fields"`
	Key        []string              `yaml:"key,omitempty" json:"key,omitempty"`
	Screenshot bool                  `yaml:"screenshot,omitempty" json:"screenshot,omitempty"`
	Render     bool                  `yaml:"render,omitempty" json:"render,omitempty"`
	WaitFor    string                `yaml:"wait_for,omitempty" json:"wait_for,omitempty"`
	Limits     Limits                `yaml:"limits,omitempty" json:"limits"`
}
type Limits struct {
	Workers int           `yaml:"workers" json:"workers"`
	Pages   int           `yaml:"pages" json:"pages"`
	Depth   int           `yaml:"depth" json:"depth"`
	Delay   time.Duration `yaml:"delay" json:"delay"`
	Timeout time.Duration `yaml:"timeout" json:"timeout"`
	Bytes   int64         `yaml:"bytes" json:"bytes"`
	Retries int           `yaml:"retries" json:"retries"`
}
type Field struct {
	CSS      string `yaml:"css,omitempty" json:"css,omitempty"`
	XPath    string `yaml:"xpath,omitempty" json:"xpath,omitempty"`
	JSONPath string `yaml:"jsonpath,omitempty" json:"jsonpath,omitempty"`
	JSONLD   string `yaml:"jsonld,omitempty" json:"jsonld,omitempty"`
	Regex    string `yaml:"regex,omitempty" json:"regex,omitempty"`
	Attr     string `yaml:"attr,omitempty" json:"attr,omitempty"`
	Type     string `yaml:"type,omitempty" json:"type,omitempty"`
	Required bool   `yaml:"required,omitempty" json:"required,omitempty"`
}

func Parse(data []byte) (Spec, error) {
	defaults := Spec{Limits: Limits{Workers: 4, Pages: 100, Depth: 2, Delay: time.Second, Timeout: 20 * time.Second, Bytes: 4 << 20, Retries: 2}}
	s := defaults
	if err := decodeYAML(data, &s); err != nil {
		var table map[string]any
		if e := toml.Unmarshal(data, &table); e != nil || len(table) == 0 {
			return s, err
		}
		normalized, e := yaml.Marshal(table)
		if e != nil {
			return s, e
		}
		s = defaults
		if e = decodeYAML(normalized, &s); e != nil {
			return s, e
		}
	}
	if s.Screenshot && !s.Render {
		return s, fmt.Errorf("screenshot requires render")
	}
	if s.Version != 1 || strings.TrimSpace(s.Name) == "" {
		return s, fmt.Errorf("version 1 and name required")
	}
	if err := ValidateContact(s.Contact); err != nil {
		return s, err
	}
	if len(s.Seeds)+len(s.Sitemaps)+len(s.Feeds) == 0 || len(s.Fields) == 0 {
		return s, fmt.Errorf("entry points and fields required")
	}
	l := s.Limits
	if l.Workers < 1 || l.Workers > 64 || l.Pages < 1 || l.Depth < 0 || l.Delay <= 0 || l.Timeout <= 0 || l.Bytes < 1 || l.Bytes > 128<<20 || l.Retries < 0 || l.Retries > 8 {
		return s, fmt.Errorf("invalid crawl limits")
	}
	for _, k := range s.Key {
		if _, ok := s.Fields[k]; !ok {
			return s, fmt.Errorf("unknown key field %q", k)
		}
	}
	for k, paths := range s.Scope {
		u, e := frontier.Normalize("", k)
		if e != nil || frontier.Origin(u) != k || len(paths) == 0 {
			return s, fmt.Errorf("invalid scope origin %q", k)
		}
		for _, p := range paths {
			if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "?#%\\") || strings.TrimSuffix(p, "/") != strings.TrimSuffix(path.Clean(p), "/") {
				return s, fmt.Errorf("invalid scope path %q", p)
			}
		}
	}
	for _, group := range [][]string{s.Seeds, s.Sitemaps, s.Feeds} {
		for i, raw := range group {
			u, e := frontier.Normalize("", raw)
			if e != nil {
				return s, e
			}
			group[i] = u
			if len(s.Scope) > 0 && !frontier.Scope(s.Scope).Allows(u) {
				return s, fmt.Errorf("seed outside scope: %s", u)
			}
		}
	}
	return s, s.validateAccess()
}
func decodeYAML(data []byte, target *Spec) error {
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if e := d.Decode(target); e != nil {
		return e
	}
	if e := d.Decode(new(any)); e != io.EOF {
		return fmt.Errorf("expected one spider document")
	}
	return nil
}

func ValidateContact(contact string) error {
	if addr, e := mail.ParseAddress(contact); e == nil && addr.Address == contact {
		return nil
	}
	if u, e := url.Parse(contact); e == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && !strings.ContainsAny(contact, " \t\r\n()") {
		return nil
	}
	return fmt.Errorf("contact must be an operator email or HTTPS contact URL")
}
func (s Spec) Allowed() frontier.Scope {
	if len(s.Scope) > 0 {
		return s.Scope
	}
	m := frontier.Scope{}
	for _, group := range [][]string{s.Seeds, s.Sitemaps, s.Feeds} {
		for _, u := range group {
			m[frontier.Origin(u)] = []string{"/"}
		}
	}
	return m
}
func (s Spec) Hash() string { b, _ := json.Marshal(s); return fmt.Sprintf("%x", sha256.Sum256(b)) }
func (s Spec) Names() []string {
	keys := make([]string, 0, len(s.Fields))
	for k := range s.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
