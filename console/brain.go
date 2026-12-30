package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"stiletto/internal/frontier"
	"stiletto/pkg/sdk"
)

type columnRule struct {
	Column   int    `json:"column"`
	Name     string `json:"name"`
	Required bool   `json:"required"`
}
type extractionPlan struct {
	Group    int          `json:"group"`
	Fields   []columnRule `json:"fields"`
	Where    int          `json:"where"`
	Contains string       `json:"contains"`
}

type planMemory struct {
	file  string
	plans map[string]extractionPlan
}

func loadPlans(file string) planMemory {
	m := planMemory{file: file}
	if data, err := os.ReadFile(file); err == nil && len(data) <= 1<<20 {
		if json.Unmarshal(data, &m.plans) != nil {
			m.plans = nil
		}
	}
	if m.plans == nil {
		m.plans = make(map[string]extractionPlan)
	}
	return m
}

// The console serializes runs. Only a fingerprint and validated column
// numbers/names are persisted. A literal filter stays in the user's goal.
func (m *planMemory) save(key string, p extractionPlan) error {
	if m.plans == nil {
		m.plans = map[string]extractionPlan{}
	}
	if len(m.plans) >= 256 {
		for k := range m.plans {
			delete(m.plans, k)
			break
		}
	}
	m.plans[key] = p
	if m.file == "" {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(m.file), ".byte-rules-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(m.plans)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), m.file)
}

type columnGroup struct {
	Label   string   `json:"label"`
	Columns []string `json:"columns"`
	Types   []string `json:"types"`
	rows    []sdk.Record
}

var safeColumn = regexp.MustCompile(`^[a-z][a-z0-9_]{0,38}$`)
var safeHint = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_ .@\[\]-]{0,64}$`)
var secretHint = regexp.MustCompile(`(?i)(password|session|auth($|[^o]|orization)|token|secret|cookie|api.?key|csrf|nonce|bearer|sk-)`)

func visibleColumn(k string) bool {
	return safeHint.MatchString(k) && !secretHint.MatchString(k) && !strings.Contains(strings.ReplaceAll(k, " @", ""), "@")
}

var moneyHint = regexp.MustCompile(`(?i)([$€£¥₹]|\b(ars|brl|usd|eur|gbp|mxn)\b)`)
var numericHint = regexp.MustCompile(`^[+-]?[0-9][0-9., ]*$`)
var imageHint = regexp.MustCompile(`(?i)\.(avif|bmp|gif|jpe?g|png|webp)([?#]|$)`)

// The planner can distinguish two unnamed spans without seeing their values.
func columnType(rows []sdk.Record, column string) string {
	for _, row := range rows[:min(len(rows), 12)] {
		v := row.Fields[column]
		if v == nil {
			continue
		}
		switch v.(type) {
		case int, int64, float64:
			return "number"
		case bool:
			return "boolean"
		case string:
			text := strings.TrimSpace(v.(string))
			switch {
			case text == "":
				continue
			case imageHint.MatchString(text):
				return "image"
			case strings.HasPrefix(text, "https://") || strings.HasPrefix(text, "http://"):
				return "url"
			case numericHint.MatchString(text):
				return "number"
			case moneyHint.MatchString(text):
				return "currency"
			default:
				return "text"
			}
		default:
			return "object"
		}
	}
	return "unknown"
}

func existingGroup(rows []sdk.Record) []columnGroup {
	if len(rows) == 0 {
		return nil
	}
	var names []string
	for _, k := range recordNames(rows) {
		if visibleColumn(k) {
			names = append(names, k)
		}
		if len(names) == 32 {
			break
		}
	}
	if len(names) == 0 {
		return nil
	}
	types := make([]string, len(names))
	for i, name := range names {
		types[i] = columnType(rows, name)
	}
	return []columnGroup{{Label: "records", Columns: names, Types: types, rows: rows}}
}

// No model output can add a value or a URL to a row. Column selection,
// matching, provenance and duplicate detection are local.
func (p extractionPlan) apply(groups []columnGroup, goal string) ([]sdk.Record, string) {
	if p.Group < 0 || p.Group >= len(groups) || len(p.Fields) < 1 || len(p.Fields) > 10 {
		return nil, "invalid group or field count"
	}
	g := groups[p.Group]
	names := map[string]bool{}
	used := map[int]bool{}
	for _, f := range p.Fields {
		if f.Column < 0 || f.Column >= len(g.Columns) || !safeColumn.MatchString(f.Name) || secretHint.MatchString(f.Name) || names[f.Name] || used[f.Column] {
			return nil, "invalid or duplicate field"
		}
		used[f.Column], names[f.Name] = true, true
	}
	needle := words(p.Contains)
	if p.Where < -1 || p.Where >= len(g.Columns) || (p.Where < 0) != (needle == "") || len(needle) > 80 || needle != "" && !strings.Contains(" "+words(goal)+" ", " "+needle+" ") {
		return nil, "filter must be literal text from the goal"
	}
	seen := make(map[[32]byte]bool)
	hit := make(map[string]bool)
	var out []sdk.Record
	var eligible int
	for _, src := range g.rows {
		row := record()
		row.URL = src.URL
		valid := true
		for _, f := range p.Fields {
			col := g.Columns[f.Column]
			value := src.Fields[col]
			if value == nil || strings.TrimSpace(fmt.Sprint(value)) == "" {
				if f.Required {
					valid = false
				}
				continue
			}
			if strings.HasSuffix(f.Name, "_url") {
				base, _ := url.Parse(src.URL)
				if base == nil {
					base = &url.URL{}
				}
				ref := strings.TrimSpace(fmt.Sprint(value))
				link := ""
				if strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "../") ||
					strings.HasPrefix(ref, "https://") || strings.HasPrefix(ref, "http://") || imageHint.MatchString(ref) {
					link = photoLink(base, ref)
				}
				if link == "" {
					if f.Required {
						valid = false
					}
					continue
				}
				value = link
			}
			row.Fields[f.Name] = value
			row.Provenance[f.Name] = src.Provenance[col]
		}
		if !valid || len(row.Fields) == 0 {
			continue
		}
		for k := range row.Fields {
			hit[k] = true
		}
		eligible++
		if needle != "" {
			value := src.Fields[g.Columns[p.Where]]
			if value == nil || !matchesWords(fmt.Sprint(value), needle) {
				continue
			}
		}
		data, _ := json.Marshal(row.Fields)
		id := sha256.Sum256(data)
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, row)
		if len(out) == maxRecords {
			break
		}
	}
	if len(hit) != len(names) || eligible == 0 {
		return nil, "missing or unusable columns"
	}
	if eligible*2 < len(g.rows) && needle == "" {
		return nil, "required columns are empty on most rows"
	}
	return out, ""
}

func matchesWords(v, needle string) bool {
	text := " " + words(v) + " "
	if strings.Contains(text, " "+needle+" ") {
		return true
	}
	if strings.HasSuffix(needle, "s") && len(needle) > 4 {
		for _, suffix := range []string{"s", "es"} {
			if strings.Contains(text, " "+strings.TrimSuffix(needle, suffix)+" ") {
				return true
			}
		}
	}
	return false
}

func (a *attempts) hasBrain() bool {
	return a.server != nil && a.job.Mode == "auto" && a.server.brain.provider(a.job.Brain) != nil
}

// Choosing MiniMax requests automatic pattern analysis, including listings
// the built-in extractor already recognizes and jobs without instructions.
func (a *attempts) scanRecords() bool {
	return a.hasBrain() && (a.job.Goal != "" || a.job.Brain == "minimax")
}

func (a *attempts) brainLimit() int {
	if a.job.Calls == 1 {
		return 1
	}
	return 2
}

func (a *attempts) brainName() string {
	switch a.job.Brain {
	case "openai":
		return "OpenAI API"
	case "minimax":
		return "MiniMax"
	default:
		return "Codex"
	}
}

func (a *attempts) accepted(p extractionPlan, groups []columnGroup, rows []sdk.Record, label string) ([]sdk.Record, string, bool) {
	a.brainMatched = true
	a.brainSelector = groups[p.Group].Label
	if a.brainSelector == "records" {
		a.brainSelector = ""
	}
	var names []string
	for _, r := range p.Fields {
		names = append(names, r.Name)
	}
	source := a.brainSelector
	if source == "" {
		source = "records"
	}
	a.emit("brain", fmt.Sprintf("Validated pattern · %s → %s · Unique rows: %d", source, strings.Join(names, ", "), len(rows)), nil)
	if len(rows) == 0 {
		a.emit("brain", "No rows match the filter.", nil)
	}
	return rows, label, true
}

func (a *attempts) adapt(ctx context.Context, raw string, groups []columnGroup) ([]sdk.Record, string, bool) {
	if !a.hasBrain() || len(groups) == 0 || ctx.Err() != nil {
		return nil, "", false
	}
	b := a.server.brain
	goal := strings.TrimSpace(a.job.Goal)
	schema, _ := json.Marshal(groups)
	for len(schema) > 5200 && len(groups) > 1 {
		groups = groups[:len(groups)-1]
		schema, _ = json.Marshal(groups)
	}
	if len(schema) > 5200 {
		return nil, "", false
	}
	namespace := "v1"
	if a.job.Brain == "minimax" {
		namespace = "minimax/" + b.mini.model
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(namespace+"\n"+frontier.Origin(raw)+"\n"+goal+"\n"+string(schema))))
	p, ok := a.pagePlans[key]
	if !ok && !a.job.RescanPatterns {
		p, ok = b.memory.plans[key]
	}
	if ok {
		if rows, issue := p.apply(groups, goal); issue == "" {
			a.emit("attempt", "Memory · pattern verified against current data · no new request to "+a.brainName(), nil)
			return a.accepted(p, groups, rows, "Byte’s memory")
		}
		delete(b.memory.plans, key)
		delete(a.pagePlans, key)
		a.emit("warn", "The structure changed. Checking the fields again.", nil)
	}
	provider, name := b.provider(a.job.Brain), a.brainName()
	limit := a.brainLimit()
	if !a.brainStopped && a.brainCalls >= limit {
		a.emit("warn", "This URL has reached its AI request limit.", nil)
		a.brainStopped = true
	}
	if provider == nil || a.brainStopped {
		return nil, "", false
	}
	if a.job.Brain == "minimax" {
		var detected []string
		for _, g := range groups {
			detected = append(detected, fmt.Sprintf("%s (%d × %d)", g.Label, len(g.rows), len(g.Columns)))
		}
		a.emit("brain", "Structures · rows × fields · "+strings.Join(detected, " · "), nil)
	}
	var previous any
	for a.brainCalls < limit && ctx.Err() == nil {
		input, _ := json.Marshal(map[string]any{"goal": goal, "groups": groups, "correction": previous})
		a.brainCalls++
		a.patternCalls++
		action := "looking for patterns"
		if previous != nil {
			action = "correcting the pattern"
		}
		a.emit("attempt", fmt.Sprintf("%s · %s (%d/%d)", name, action, a.brainCalls, limit), nil)
		child, cancel := context.WithTimeout(ctx, 32*time.Second)
		maxOut := a.job.OutputTokens
		if maxOut != 512 && maxOut != 2048 {
			maxOut = 1024
		}
		reply, err := provider(child, input, maxOut)
		cancel()
		if ctx.Err() != nil {
			return nil, "", false
		}
		if reply.Tokens > 0 {
			a.emit("info", fmt.Sprintf("%s · %d tokens reported", name, reply.Tokens), nil)
		}
		if err != nil {
			a.emit("warn", err.Error(), nil)
			if err == errPlan {
				previous = map[string]string{"problem": "invalid output, return only a complete plan"}
				continue
			}
			a.brainStopped = true
			break
		}
		p := reply.Plan
		if p.Group == -1 {
			a.emit("warn", "These fields do not satisfy the request.", nil)
			break
		}
		rows, issue := p.apply(groups, goal)
		if issue != "" {
			a.emit("warn", "The plan failed field validation.", nil)
			previous = map[string]any{"problem": issue, "group": p.Group}
			continue
		}
		// Filtered plans are useful within pagination, but never write a
		// fragment of the user's instructions to the memory file.
		if p.Contains == "" {
			if err := b.memory.save(key, p); err != nil {
				a.emit("warn", "Could not save the rules to disk.", nil)
			}
		}
		if a.pagePlans == nil {
			a.pagePlans = make(map[string]extractionPlan)
		}
		a.pagePlans[key] = p
		return a.accepted(p, groups, rows, "AI · "+name)
	}
	return nil, "", false
}

func sortGroups(groups []columnGroup) {
	sort.SliceStable(groups, func(i, j int) bool {
		score := func(g columnGroup) int { return min(len(g.rows), 10) * min(10, len(g.Columns)) }
		return score(groups[i]) > score(groups[j])
	})
}
