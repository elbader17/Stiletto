package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"stiletto/internal/extract"
	"stiletto/internal/spec"
	"stiletto/internal/store"
)

func TestStrategies(t *testing.T) {
	const raw = "https://example.org/catalog"
	for _, tt := range []struct {
		mode, selector, attr, media, sample, key, value string
	}{
		{"auto", "", "", "text/html", `<title>Book</title><meta name="description" content="Novel">`, "description", "Novel"},
		{"auto", "", "", "application/json", `{"items":[{"name":"Mouse"}]}`, "name", "Mouse"},
		{"auto", "", "", "text/csv", "id,title\n3,House\n", "title", "House"},
		{"links", "", "", "text/html", `<a href="/x">X</a>`, "href", "/x"},
		{"images", "", "", "text/html", `<img src="/x.jpg" alt="X">`, "alt", "X"},
		{"css", ".card", "data-id", "text/html", `<p class="card" data-id="42">Price</p>`, "value", "42"},
	} {
		t.Run(tt.mode+tt.media, func(t *testing.T) {
			s := spec.Spec{Seeds: []string{raw}}
			body := []byte(tt.sample)
			_, err := infer(&s, job{Mode: tt.mode, Selector: tt.selector, Attribute: tt.attr}, body, tt.media, "")
			if err != nil {
				t.Fatal(err)
			}
			x, err := extract.Compile(s)
			if err != nil {
				t.Fatal(err)
			}
			result, err := x.Extract(raw, body, tt.media, "")
			if err != nil || len(result.Records) != 1 || result.Records[0].Fields[tt.key] != tt.value {
				t.Fatalf("result %+v, err %v", result, err)
			}
			withdrawn, err := x.Extract(raw, body, tt.media, "noindex")
			if err != nil || !withdrawn.Withdrawn || len(withdrawn.Records) > 0 {
				t.Fatal(withdrawn, err)
			}
		})
	}
}

func TestDirectoryExtraction(t *testing.T) {
	const seed = "https://example.org/"
	const menu = `<select><option value="">Select a country</option>
		<option value="https://example.org/ar">Argentina</option>
		<option value="https://example.org/br">Brazil</option>
		<option value="http://example.org/uy">Uruguay</option></select>`
	body := []byte(menu)
	s := spec.Spec{Seeds: []string{seed}}
	if _, err := infer(&s, job{Mode: "auto"}, body, "text/html", ""); err != nil {
		t.Fatal(err)
	}
	x, err := extract.Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	result, err := x.Extract(seed, body, "text/html", "")
	if err != nil || len(result.Records) != 3 || result.Records[0].Fields["text"] != "Argentina" || result.Records[0].Fields["href"] != "https://example.org/ar" {
		t.Fatal(result, err)
	}
	if linkDirectory([]byte("<article>News</article>"+menu)) || linkDirectory([]byte(menu+menu)) {
		t.Fatal("a navigation menu replaced ordinary page content")
	}
}

func testServer(t *testing.T) (*server, *httptest.Server) {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.sqlite"), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	srv := httptest.NewUnstartedServer(nil)
	app := &server{host: srv.Listener.Addr().String(), contact: "test@example.org", db: db}
	srv.Config.Handler = app.handler()
	srv.Start()
	t.Cleanup(srv.Close)
	return app, srv
}

func TestConsoleStream(t *testing.T) {
	_, srv := testServer(t)
	body := strings.NewReader(`{"mode":"auto","pages":2,"url":"` + srv.URL + `/example/catalog.html"}`)
	res, err := http.Post(srv.URL+"/api/scrape", "application/json", body)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	decoder := json.NewDecoder(res.Body)
	var count, plans int
	var last string
	for {
		var ev event
		if err = decoder.Decode(&ev); err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		last = ev.Type
		switch ev.Type {
		case "error":
			t.Fatal(ev.Message)
		case "plan":
			plans++
			plan := ev.Data.(map[string]any)
			if plan["selector"] != "article" || plan["label"] != "HTML listing · CSS article" {
				t.Fatal(ev)
			}
		case "row":
			count++
			row := ev.Data.(map[string]any)
			if row["sources"].(map[string]any)["price"] == nil || count > plans*4 {
				t.Fatal(ev)
			}
			fields := row["fields"].(map[string]any)
			if (count == 1 && fields["title"] != "Mechanical keyboard") ||
				(count == 8 && fields["title"] != "Laptop stand") {
				t.Fatal(fields)
			}
		}
	}
	if last != "done" || count != 8 || plans != 2 {
		t.Fatalf("last %s, rows %d, plans %d", last, count, plans)
	}
}

func TestConsoleBoundaries(t *testing.T) {
	app, srv := testServer(t)
	for _, address := range []string{"127.0.0.1:8888", "[::1]:3000", "[::ffff:10.0.0.1]:80", "169.254.169.254:80", "192.168.0.2:80", "100.64.0.1:80"} {
		if err := app.checkAddress("tcp", address, nil); !errors.Is(err, errPrivate) {
			t.Fatal(address, err)
		}
	}
	for _, test := range []struct {
		origin, body string
		code         int
	}{
		{"https://example.org", `{}`, 403},
		{srv.URL, `{"pages":6}`, 400},
		{srv.URL, `{"pages":1,"mode":"auto","url":"` + srv.URL + `/api/status"}`, 200},
	} {
		r, err := http.NewRequest(http.MethodPost, srv.URL+"/api/scrape", strings.NewReader(test.body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", test.origin)
		r.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != test.code {
			t.Fatalf("%s %d %v", data, res.StatusCode, err)
		}
		if test.code == 200 && (!strings.Contains(string(data), "robots.txt disallows") || strings.Contains(string(data), `"type":"row"`)) {
			t.Fatalf("%s", data)
		}
	}
}
