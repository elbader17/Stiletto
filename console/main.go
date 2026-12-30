// Command console serves Stiletto's local, interactive scraper.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"stiletto/internal/spec"
	"stiletto/internal/store"
)

//go:embed web
var assets embed.FS

type server struct {
	brain         *brain
	index         *publicIndex
	host, contact string
	unsplash      *unsplashClient
	db            *store.DB
	busy          sync.Mutex
	dev           bool
}

func main() {
	port := flag.Int("port", 7331, "Local port")
	state := flag.String("state", ".stiletto/console.sqlite", "Audit log and per-site limits")
	dev := flag.Bool("dev", false, "Serve files from console/web in the repository")
	flag.Parse()
	contact := os.Getenv("STILETTO_CONTACT")
	if contact == "" {
		contact = "https://github.com/elbader17/Stiletto"
	}
	if err := spec.ValidateContact(contact); err != nil {
		log.Fatal("STILETTO_CONTACT requires an email address or HTTPS URL")
	}
	db, err := store.Open(context.Background(), *state, "console")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil {
		log.Fatal(err)
	}
	app := &server{brain: newBrain(*state), index: &publicIndex{}, host: ln.Addr().String(), contact: contact, db: db, dev: *dev,
		unsplash: &unsplashClient{key: strings.TrimSpace(os.Getenv("UNSPLASH_ACCESS_KEY"))}}
	httpServer := http.Server{Handler: app.handler(), ReadTimeout: 10 * time.Second, WriteTimeout: 100 * time.Second, IdleTimeout: 60 * time.Second}
	fmt.Println("Stiletto  http://" + app.host)
	log.Fatal(httpServer.Serve(ln))
}

func (s *server) handler() http.Handler {
	web, err := fs.Sub(assets, "web")
	if err != nil {
		panic(err)
	}
	if s.dev {
		web = os.DirFS("console/web")
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServer(http.FS(web)))
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"brain": s.brain.status(), "contact": s.contact, "unsplash": s.unsplash != nil && s.unsplash.key != ""})
	})
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintln(w, "User-agent: *\nAllow: /example/\nDisallow: /")
	})
	mux.HandleFunc("POST /api/brain/minimax", s.configureMiniMax)
	mux.HandleFunc("POST /api/scrape", s.scrape)
	mux.HandleFunc("GET /api/preview", previewHandler(s.contact))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https://images.unsplash.com https://plus.unsplash.com; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		origin := r.Header.Get("Origin")
		if r.Host != s.host || (origin != "" && origin != "http://"+s.host) {
			http.Error(w, "Origin not allowed", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

var errPrivate = errors.New("only public addresses and the example catalog are allowed")

// Control receives the resolved address of each actual TCP connection.
// Never grant an exception to a hostname merely because a lookup looked safe.
func (s *server) checkAddress(network, address string, conn syscall.RawConn) error {
	if address == s.host {
		return nil
	}
	return checkPublicAddress(network, address, conn)
}

func checkPublicAddress(_, address string, _ syscall.RawConn) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil {
		return errPrivate
	}
	ip := target.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() ||
		netip.MustParsePrefix("100.64.0.0/10").Contains(ip) ||
		netip.MustParsePrefix("::/96").Contains(ip) ||
		netip.MustParsePrefix("64:ff9b::/96").Contains(ip) {
		return errPrivate
	}
	return nil
}

type job struct {
	Brain, Goal         string
	Calls, OutputTokens int
	URL                 string
	Mode                string
	Pages               int
	Selector            string
	Attribute           string
	SameOriginOnly      bool
	PublishedOnly       bool
	MiniMaxSearch       bool
	RescanPatterns      bool
	// Never deserialize a credential from a saved job or include it in events.
	accessKey string
}

type event struct {
	Type    string `json:"type"`
	Message string `json:"message,omitempty"`
	Data    any    `json:"data,omitempty"`
}

func (s *server) scrape(w http.ResponseWriter, r *http.Request) {
	var j job
	if r.Header.Get("Content-Type") != "application/json" ||
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&j) != nil ||
		j.Pages < 1 || j.Pages > 5 || len(j.Goal) > 960 {
		http.Error(w, "Check the URL and page limit.", 400)
		return
	}
	if !s.busy.TryLock() {
		http.Error(w, "A run is already in progress.", 409)
		return
	}
	defer s.busy.Unlock()
	j.Goal = strings.TrimSpace(j.Goal)
	if j.Brain != "" && j.Brain != "off" && (j.Mode != "auto" || s.brain.provider(j.Brain) == nil) {
		http.Error(w, "The selected AI provider is unavailable. Check Settings.", 400)
		return
	}
	j.accessKey = strings.TrimSpace(r.Header.Get("X-Unsplash-Access-Key"))
	w.Header().Set("Content-Type", "application/x-ndjson")
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	enc := json.NewEncoder(w)
	flush := http.NewResponseController(w)
	emit := func(kind, message string, data any) {
		if enc.Encode(event{kind, message, data}) != nil || flush.Flush() != nil {
			cancel()
		}
	}
	if err := s.run(ctx, j, emit); err != nil {
		message, category := explain(err)
		emit("error", message, category)
		return
	}
	emit("done", "Extraction complete", nil)
}
