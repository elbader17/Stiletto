package toolbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

type echo struct {
	Text string `json:"text"`
}

func echoes() Registry {
	return Registry{Define("echo", "Echo text", echo{"hello"}, func(ctx context.Context, arg echo) (echo, error) { return arg, nil }, nil)}
}

func TestJSONValidationAndBounds(t *testing.T) {
	tool := echoes()[0]
	for _, test := range []struct{ raw, code string }{
		{`{"Text":"bad case"}`, "invalid_arguments"},
		{`{}`, "invalid_arguments"},
		{`{"text":1}`, "invalid_arguments"},
		{`{"text":"a","text":"b"}`, "invalid_json"},
		{`{"text":"a"} {}`, "invalid_json"},
		{`{"text":"\ud800"}`, "invalid_json"},
		{strings.Repeat("a", MaxInput+1), "input_too_large"},
		{`{"text":"` + strings.Repeat("a", MaxOutput) + `"}`, "output_too_large"},
	} {
		result, problem := tool.Call(context.Background(), []byte(test.raw))
		if len(result) != 0 || problem == nil || problem.Code != test.code || problem.Hint == "" {
			t.Fatal(test.code, problem)
		}
	}
}

const initMessage = `{"jsonrpc":"2.0","method":"initialize","id":1,"params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
`

func exchange(t *testing.T, request string) map[string]fields {
	t.Helper()
	var output bytes.Buffer
	if err := echoes().Serve(context.Background(), "test", strings.NewReader(request), &output); err != nil {
		t.Fatal(err)
	}
	responses := map[string]fields{}
	for _, line := range bytes.Split(bytes.TrimSpace(output.Bytes()), []byte{'\n'}) {
		var res fields
		if err := json.Unmarshal(line, &res); err != nil || stringParam(res["jsonrpc"]) != "2.0" || res["id"] == nil {
			t.Fatalf("bad protocol response: %s (%v)", line, err)
		}
		id := string(res["id"])
		if _, duplicate := responses[id]; duplicate {
			t.Fatal("unexpected response", string(line))
		}
		responses[id] = res
	}
	return responses
}

func TestMCPRoundTrip(t *testing.T) {
	request := `{"jsonrpc":"2.0","id":0,"method":"tools/list"}
` + initMessage + `{"jsonrpc":"2.0","id":"ping","method":"ping"}
{"jsonrpc":"2.0","method":"notifications/unknown"}
{"jsonrpc":"2.0","id":3,"method":"tools/list"}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"echo","arguments":{"text":"line one\nline two"}}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"echo","arguments":{"path":"secret"}}}
{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"run"}}
{"jsonrpc":"2.0","id":7,"method":"resources/read"}
{"jsonrpc":"2.0","id":8,"method":"initialize"}
`
	got := exchange(t, request)
	if len(got) != 9 || !bytes.Contains(got["1"]["result"], []byte(Protocol)) || string(got[`"ping"`]["result"]) != "{}" {
		t.Fatal(got)
	}
	for id, code := range map[string]string{"0": "-32002", "6": "-32602", "7": "-32601", "8": "-32600"} {
		if !bytes.Contains(got[id]["error"], []byte(code)) {
			t.Fatal(id, string(got[id]["error"]))
		}
	}
	if !bytes.Contains(got["3"]["result"], []byte(`"outputSchema"`)) || !bytes.Contains(got["3"]["result"], []byte(`"readOnlyHint":true`)) {
		t.Fatal(string(got["3"]["result"]))
	}
	var ok struct {
		Structured echo `json:"structuredContent"`
		Content    []echo
		IsError    bool
	}
	if err := json.Unmarshal(got["4"]["result"], &ok); err != nil || ok.IsError || ok.Structured.Text != "line one\nline two" || len(ok.Content) != 1 || ok.Content[0].Text != `{"text":"line one\nline two"}` {
		t.Fatal(ok, err)
	}
	if !bytes.Contains(got["5"]["result"], []byte(`"isError":true`)) || !bytes.Contains(got["5"]["result"], []byte("invalid_arguments")) {
		t.Fatal(string(got["5"]["result"]))
	}
}

func TestMCPCompatibilityAndProtocolErrors(t *testing.T) {
	for _, bad := range []string{`{`, `[]`, `{"jsonrpc":"2.0","id":2,"Method":"ping"}`, `{"jsonrpc":"2.0","method":"ping","id":null}`, `{"jsonrpc":"2.0","method":"ping","method":"tools/list","id":3}`} {
		r := exchange(t, bad+"\n")
		if len(r) != 1 || r["null"]["error"] == nil {
			t.Fatal(bad, r)
		}
	}
	for _, ver := range []string{"2024-11-05", "2025-03-26", "2025-06-18", "2030-12-31"} {
		r := exchange(t, strings.Replace(initMessage, Protocol, ver, 1)+`{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"text":"test"}}}
`)
		want := ver
		if ver > "2025-11-25" {
			want = Protocol
		}
		if !bytes.Contains(r["1"]["result"], []byte(want)) || bytes.Contains(r["2"]["result"], []byte("outputSchema")) != (want >= "2025-06-18") ||
			bytes.Contains(r["3"]["result"], []byte("structuredContent")) != (want >= "2025-06-18") || !bytes.Contains(r["3"]["result"], []byte("test")) {
			t.Fatal(ver, r)
		}
	}
}

func TestMCPRecoversFromOversizedFrameAndInvalidParams(t *testing.T) {
	for _, frame := range []string{
		strings.Repeat("x", maxFrame+1),
		`{"jsonrpc":"2.0","id":{},"method":"ping","params":[]}`,
	} {
		reply := exchange(t, frame+"\n"+`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
		if len(reply) != 2 || reply["null"]["error"] == nil || string(reply["2"]["result"]) != "{}" {
			t.Fatal(reply)
		}
	}
}

func TestMCPCancellationAndEOF(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ready := make(chan bool, 1)
	tools := Registry{Define("block", "wait", echo{}, func(ctx context.Context, in echo) (echo, error) {
		ready <- true
		<-ctx.Done()
		return echo{}, ctx.Err()
	}, nil)}
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- tools.Serve(ctx, "test", reader, &out) }()
	if _, err := io.WriteString(writer, initMessage+`{"jsonrpc":"2.0","id":"work","method":"tools/call","params":{"name":"block","arguments":{"text":"x"}}}
`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := io.WriteString(writer, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"w\u006frk"}}
`); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	if err := <-done; err != nil || !strings.Contains(out.String(), "cancelled") {
		t.Fatal(out.String(), err)
	}
}

func TestMCPShutdownWhileIdle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	cancel()
	if err := echoes().Serve(ctx, "test", r, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
