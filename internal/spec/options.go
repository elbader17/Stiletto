package spec

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Quality struct {
	MinRecords       int                `yaml:"min_records,omitempty" json:"min_records,omitempty"`
	MaxDropPercent   *float64           `yaml:"max_drop_percent,omitempty" json:"max_drop_percent,omitempty"`
	UniqueKeys       bool               `yaml:"unique_keys,omitempty" json:"unique_keys,omitempty"`
	RequiredCoverage map[string]float64 `yaml:"required_coverage,omitempty" json:"required_coverage,omitempty"`
	AllowEmpty       bool               `yaml:"allow_empty,omitempty" json:"allow_empty,omitempty"`
	EmptySelector    string             `yaml:"empty_selector,omitempty" json:"empty_selector,omitempty"`
	OnFailure        string             `yaml:"on_failure,omitempty" json:"on_failure,omitempty"`
}
type Assets struct {
	Images Images `yaml:"images" json:"images"`
}
type Images struct {
	Enabled     bool     `yaml:"enabled" json:"enabled"`
	Download    bool     `yaml:"download" json:"download"`
	Directory   string   `yaml:"directory,omitempty" json:"directory,omitempty"`
	Fields      []string `yaml:"fields,omitempty" json:"fields,omitempty"`
	Deduplicate bool     `yaml:"deduplicate,omitempty" json:"deduplicate,omitempty"`
	MaxSize     string   `yaml:"max_size,omitempty" json:"max_size,omitempty"`
	Limit       int      `yaml:"limit,omitempty" json:"limit,omitempty"`
	Formats     []string `yaml:"formats,omitempty" json:"formats,omitempty"`
	Thumbnails  bool     `yaml:"generate_thumbnails,omitempty" json:"generate_thumbnails,omitempty"`
}

func (o Images) ByteLimit() int64 {
	v := strings.ToUpper(o.MaxSize)
	for _, u := range []struct {
		suffix string
		factor int64
	}{{"MB", 1 << 20}, {"KB", 1 << 10}, {"B", 1}, {"", 1}} {
		if strings.HasSuffix(v, u.suffix) {
			n, err := strconv.ParseInt(strings.TrimSuffix(v, u.suffix), 10, 64)
			if err != nil || n <= 0 || n > 128<<20/u.factor {
				return 0
			}
			return n * u.factor
		}
	}
	return 0
}

func (s Spec) TTL(name string) time.Duration {
	v := s.Freshness[name]
	if strings.HasSuffix(v, "d") {
		n, e := strconv.ParseInt(strings.TrimSuffix(v, "d"), 10, 32)
		if e != nil || n <= 0 || n > 36500 {
			return 0
		}
		return time.Duration(n) * 24 * time.Hour
	}
	d, _ := time.ParseDuration(v)
	return d
}
func (s *Spec) validateOptions() error {
	for name := range s.Freshness {
		_, field := s.Fields[name]
		if (!field && name != "catalog" && name != "prices" && name != "descriptions" && name != "images") || s.TTL(name) <= 0 {
			return fmt.Errorf("invalid freshness for %q", name)
		}
	}
	if q := s.Quality; q != nil {
		valid := func(f float64) bool { return !math.IsNaN(f) && f >= 0 && f <= 100 }
		if q.MinRecords < 0 || q.MaxDropPercent != nil && !valid(*q.MaxDropPercent) || q.OnFailure != "" && q.OnFailure != "quarantine" || q.AllowEmpty && q.EmptySelector != "" {
			return fmt.Errorf("invalid quality rules")
		}
		for k, v := range q.RequiredCoverage {
			if _, ok := s.Fields[k]; !ok || !valid(v) {
				return fmt.Errorf("invalid coverage for %q", k)
			}
		}
	}
	if s.Assets == nil {
		return nil
	}
	o := &s.Assets.Images
	if o.Directory == "" {
		o.Directory = "images"
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(o.Directory) || o.Directory == "thumbnails" {
		return fmt.Errorf("invalid image directory")
	}
	if o.MaxSize == "" {
		o.MaxSize = "5MB"
	}
	if o.Limit == 0 {
		o.Limit = 1000
	}
	if o.Limit < 1 || o.Limit > 100000 || o.ByteLimit() == 0 {
		return fmt.Errorf("invalid image download limits")
	}
	if len(o.Formats) == 0 {
		o.Formats = []string{"jpeg", "png", "webp"}
	}
	for _, f := range o.Formats {
		if f != "jpeg" && f != "png" && f != "webp" {
			return fmt.Errorf("unsupported image format %q", f)
		}
	}
	for _, f := range o.Fields {
		if _, ok := s.Fields[f]; !ok {
			return fmt.Errorf("unknown image field %q", f)
		}
	}
	return nil
}
