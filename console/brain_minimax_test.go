package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestMiniMaxExtraction(t *testing.T) {
	const key = "only-for-test-transport"
	requests := 0
	client := modelClient()
	client.Transport = brainTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.Method != "POST" || r.URL.String() != "https://api.minimax.io/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("Content-Type") != "application/json" {
			t.Fatal("invalid MiniMax request")
		}
		raw, _ := io.ReadAll(r.Body)
		var payload struct {
			Model     string
			Reasoning string `json:"reasoning_effort"`
			Limit     int    `json:"max_completion_tokens"`
			Messages  []struct{ Role, Content string }
		}
		if json.Unmarshal(raw, &payload) != nil || payload.Limit != 2048 || payload.Model != defaultMiniMaxModel || payload.Reasoning != "low" || len(payload.Messages) != 2 || payload.Messages[0].Role != "system" || !strings.Contains(payload.Messages[0].Content, planSchema) || payload.Messages[1].Role != "user" || !strings.Contains(payload.Messages[1].Content, "Title only") {
			t.Fatal("bad chat completions payload")
		}
		for _, word := range []string{key, "Table", "store.example.org", "$450"} {
			if strings.Contains(string(raw), word) {
				t.Fatalf("unexpected %s in model input", word)
			}
		}
		content := `{"group":0,"fields":[{"column":0,"name":"title","required":true}],"where":-1,"contains":""}`
		reply := fmt.Sprintf(`{"choices":[{"finish_reason":"stop","message":{"content":%q,"reasoning_content":"untrusted"}}],"usage":{"total_tokens":174},"base_resp":{"status_code":0}}`, "\x60\x60\x60json\n"+content+"\n\x60\x60\x60")
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	b := &brain{}
	b.mini.run = miniMaxProvider(key, defaultMiniMaxModel, client)
	unexpected := func(context.Context, []byte, int) (modelReply, error) {
		t.Fatal("wrong provider")
		return modelReply{}, nil
	}
	b.codex, b.api = unexpected, unexpected
	j := job{Brain: "minimax", Mode: "auto", Goal: "Title only", OutputTokens: 2048}
	r := brainRun(t, b, j, response("application/json", `[{"title":"Table"},{"title":"Chair"}]`))
	if r.err != nil || len(r.rows) != 2 || r.rows[0]["title"] != "Table" || requests != 1 || !strings.Contains(fmt.Sprint(r.attempts), "MiniMax") {
		t.Fatalf("%+v", r)
	}
}

func TestMiniMaxFailures(t *testing.T) {
	for _, tc := range []struct {
		code int
		body string
		want error
	}{
		{401, "unauthorized", errMiniMaxAuth},
		{200, `{"base_resp":{"status_code":1004,"status_msg":"sensitive provider message"}}`, errMiniMaxAuth},
		{200, `{"base_resp":{"status_code":1008}}`, errMiniMaxBalance},
		{429, "", errQuota},
		{200, `{"base_resp":{"status_code":1002}}`, errQuota},
		{400, `{"error":"invalid model"}`, errMiniMaxRequest},
		{200, `{"choices":[{"finish_reason":"length","message":{"content":"{"}}]}`, errMiniMaxLimit},
		{200, `{"choices":[{"finish_reason":"stop","message":{"content":"not JSON"}}]}`, errPlan},
		{200, `{"choices":[{"finish_reason":"tool_calls"}]}`, errModel},
		{307, "", errModel},
		{500, "internal error", errModel},
	} {
		calls := 0
		client := modelClient()
		client.Transport = brainTransport(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: tc.code, Header: http.Header{"Location": {"https://example.org/"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})
		_, err := miniMaxProvider("test", defaultMiniMaxModel, client)(context.Background(), []byte("{}"), 1024)
		if !errors.Is(err, tc.want) || calls != 1 {
			t.Errorf("status %d: %v, calls %d", tc.code, err, calls)
		}
	}
}

func TestMiniMaxLocalSettings(t *testing.T) {
	const key = "synthetic-test-credential"
	t.Setenv("MINIMAX_API_KEY", "")
	t.Setenv("BYTE_MINIMAX_MODEL", "")
	app, srv := testServer(t)
	app.brain = &brain{}
	app.brain.mini.init()
	configure := func(action, secret, origin string, code int) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"action": action, "key": secret})
		req, _ := http.NewRequest("POST", srv.URL+"/api/brain/minimax", strings.NewReader(string(raw)))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		if res.StatusCode != code || strings.Contains(string(data), key) {
			t.Fatalf("unexpected response for %s (%d)", action, res.StatusCode)
		}
	}
	configure("save", key, "https://example.org", 403)
	configure("save", key, "", 403)
	configure("save", "", srv.URL, 400)
	configure("save", "a b", srv.URL, 400)
	configure("test", "", srv.URL, 400)
	configure("save", key, srv.URL, 200)
	if app.brain.provider("minimax") == nil {
		t.Fatal("missing session key")
	}
	res, err := srv.Client().Get(srv.URL + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	if strings.Contains(string(data), key) || !strings.Contains(string(data), `"minimax":true`) {
		t.Fatal("bad provider status")
	}
	app.brain.mini.run = func(_ context.Context, input []byte, n int) (modelReply, error) {
		if !strings.Contains(string(input), "Title only") || n != 1024 {
			return modelReply{}, errPlan
		}
		return modelReply{Plan: extractionPlan{Group: 0, Where: -1, Fields: []columnRule{{0, "title", true}}}}, nil
	}
	configure("test", "", srv.URL, 200)
	configure("forget", "", srv.URL, 200)
	if app.brain.provider("minimax") != nil {
		t.Fatal("session key was retained")
	}
}

func TestMiniMaxServerKey(t *testing.T) {
	t.Setenv("MINIMAX_API_KEY", "env-test-credential")
	t.Setenv("BYTE_MINIMAX_MODEL", "MiniMax-M3")
	b := &brain{}
	b.mini.init()
	status := b.status()
	if status["minimaxModel"] != "MiniMax-M3" || status["minimaxEnv"] != true || status["minimax"] != true || strings.Contains(fmt.Sprint(status), "env-test-credential") {
		t.Fatal("bad server status")
	}
	if strings.Contains(strings.Join(codexEnv(), " "), "env-test-credential") {
		t.Fatal("MiniMax key sent to Codex")
	}
}
