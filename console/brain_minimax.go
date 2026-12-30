package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const miniMaxEndpoint = "https://api.minimax.io/v1/chat/completions"
const defaultMiniMaxModel = "MiniMax-M3.1-Flash"

// Only the provider closures retain the credential. The local status endpoint
// can be read while a user replaces or removes a key in Settings.
type miniMaxConfig struct {
	model   string
	fromEnv bool
	mu      sync.RWMutex
	run     planProvider
	search  searchProvider
}

func (m *miniMaxConfig) init() {
	m.model = strings.TrimSpace(os.Getenv("BYTE_MINIMAX_MODEL"))
	if m.model == "" {
		m.model = defaultMiniMaxModel
	}
	if key := strings.TrimSpace(os.Getenv("MINIMAX_API_KEY")); key != "" {
		m.fromEnv = true
		m.useKey(key)
	}
}

func (m *miniMaxConfig) provider() planProvider {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.run
}

func (m *miniMaxConfig) useKey(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if key == "" {
		m.run, m.search = nil, nil
		return
	}
	client := modelClient()
	m.run = miniMaxProvider(key, m.model, client)
	m.search = miniMaxSearchProvider(key, client)
}

var errMiniMaxAuth = errors.New("MiniMax rejected the key or denied access to the model. Check Settings.")
var errMiniMaxBalance = errors.New("Insufficient MiniMax balance. Check your plan or credits.")
var errMiniMaxLimit = errors.New("MiniMax reached the output token limit. Increase it in Settings.")
var errMiniMaxRequest = errors.New("MiniMax rejected the request. Check the selected model.")

func miniMaxProvider(key, model string, client *http.Client) planProvider {
	return func(ctx context.Context, input []byte, maxOutput int) (modelReply, error) {
		// MiniMax Chat Completions does not guarantee a JSON schema. Give
		// the model the shape and validate its final message locally.
		payload := map[string]any{
			"model": model, "stream": false, "max_completion_tokens": maxOutput,
			"messages": []map[string]string{
				{"role": "system", "content": plannerInstructions + "\nReturn a single JSON object without Markdown conforming to this schema:\n" + planSchema},
				{"role": "user", "content": string(input)},
			},
		}
		switch model {
		case "MiniMax-M3.1-Flash", "MiniMax-M4", "MiniMax-M4-Highspeed":
			payload["reasoning_effort"] = "low"
		case "MiniMax-M3":
			payload["thinking"] = map[string]string{"type": "disabled"}
		}
		res, err := postModel(ctx, client, miniMaxEndpoint, key, payload)
		if err != nil {
			return modelReply{}, errModel
		}
		defer res.Body.Close()
		var data struct {
			Base struct {
				Code int `json:"status_code"`
			} `json:"base_resp"`
			Error   json.RawMessage
			Choices []struct {
				Finish  string `json:"finish_reason"`
				Message struct{ Content string }
			}
			Usage struct {
				Total int `json:"total_tokens"`
			}
		}
		decodeErr := json.NewDecoder(io.LimitReader(res.Body, 256<<10)).Decode(&data)
		switch {
		case res.StatusCode == 401 || res.StatusCode == 403 || data.Base.Code == 1004:
			return modelReply{}, errMiniMaxAuth
		case res.StatusCode == 402 || data.Base.Code == 1008:
			return modelReply{}, errMiniMaxBalance
		case res.StatusCode == 429 || data.Base.Code == 1002 || data.Base.Code == 1045:
			return modelReply{}, errQuota
		case res.StatusCode == 400 || data.Base.Code == 2013:
			return modelReply{}, errMiniMaxRequest
		case res.StatusCode != 200 || decodeErr != nil || data.Base.Code != 0 || (len(data.Error) > 0 && string(data.Error) != "null"):
			return modelReply{}, errModel
		}
		reply := modelReply{Tokens: data.Usage.Total}
		if len(data.Choices) != 1 {
			return reply, errPlan
		}
		choice := data.Choices[0]
		if choice.Finish == "length" {
			return reply, errMiniMaxLimit
		}
		if choice.Finish != "stop" {
			return reply, errModel
		}
		content := strings.TrimSpace(choice.Message.Content)
		for _, prefix := range []string{"```json\n", "```\n"} {
			if strings.HasPrefix(content, prefix) && strings.HasSuffix(content, "\n```") {
				content = strings.TrimSuffix(strings.TrimPrefix(content, prefix), "\n```")
				break
			}
		}
		return parseReply(content, reply.Tokens)
	}
}

// This endpoint is separate from scrape jobs so secrets cannot enter history,
// extraction plans, or requests to a scraped site. Testing is always explicit.
func (s *server) configureMiniMax(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "http://"+s.host {
		http.Error(w, "Origin not allowed.", http.StatusForbidden)
		return
	}
	var in struct{ Action, Key string }
	if s.brain == nil || r.Header.Get("Content-Type") != "application/json" ||
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&in) != nil {
		http.Error(w, "Invalid configuration.", http.StatusBadRequest)
		return
	}
	if !s.busy.TryLock() {
		http.Error(w, "Another operation is in progress. Try again when it finishes.", http.StatusConflict)
		return
	}
	defer s.busy.Unlock()
	m := &s.brain.mini
	key := strings.TrimSpace(in.Key)
	if m.fromEnv && (in.Action != "test" || key != "") {
		http.Error(w, "The server manages this MiniMax key.", http.StatusConflict)
		return
	}
	if len(key) > 4096 || strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		http.Error(w, "Check the format of your MiniMax key.", http.StatusBadRequest)
		return
	}
	switch in.Action {
	case "save":
		if key == "" {
			http.Error(w, "Enter a MiniMax key.", http.StatusBadRequest)
			return
		}
		m.useKey(key)
	case "forget":
		m.useKey("")
	case "test":
		provider := m.provider()
		if key != "" {
			provider = miniMaxProvider(key, m.model, modelClient())
		}
		if provider == nil {
			http.Error(w, "Enter a MiniMax key.", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 32*time.Second)
		defer cancel()
		probe := []byte(`{"goal":"Title only","groups":[{"label":"records","columns":["title"],"types":["text"]}]}`)
		reply, err := provider(ctx, probe, 1024)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		p := reply.Plan
		if p.Group != 0 || len(p.Fields) != 1 || p.Fields[0].Column != 0 || !safeColumn.MatchString(p.Fields[0].Name) || p.Where != -1 || p.Contains != "" {
			http.Error(w, errPlan.Error(), http.StatusBadGateway)
			return
		}
	default:
		http.Error(w, "Invalid action.", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(s.brain.status())
}
