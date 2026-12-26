// Package server puts everything together behind an authenticated HTTP API and
// serves the web UI.
package server

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/downloads"
	"cefiro-gpu-manager/internal/fetch"
	"cefiro-gpu-manager/internal/firmware"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/logs"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/telemetry"
	"cefiro-gpu-manager/internal/tuning"
)

// Options of the server.
type Options struct {
	Listen       string
	DataDir      string
	AllowedHosts string // additional comma-separated DNS names for the panel
	Password     string // "" keeps the stored one, or generates it
	ReadOnly     bool
	TLS          bool
	Version      string
	UI           fs.FS
	Self         boot.Self
	// Downloads is what to do about them, one of downloads.Modes, until the person
	// chooses. "" is to download.
	Downloads string
	// Host is the machine to manage.
	Host host.Host
	// Open skips the login. Only for the demo mode, where there is no real host.
	Open bool
	// Prepare, when set, adds content to a new installation (demo mode).
	Prepare func(*firmware.Manager, *config.Store) error
	// Demo holds what can be done to the simulated machine from outside Cefiro,
	// such as shutting its VMs down.
	Demo map[string]func()
}

// Server is the running app.
type Server struct {
	demoMu sync.Mutex
	opt    Options
	host   host.Host
	auth   *auth
	store  *config.Store
	fw     *firmware.Manager
	tele   *telemetry.Collector
	hold   *tuning.Holder // nil when read-only
	hub    *hub
	state  *stateCache
	logs   *logs.Reader
	deeds  deeds
	// engine changes the machine; local only the app's own data, so a download
	// does not get in the way of anything else.
	engine, local *plan.Engine
	downloads     *downloads.Watcher
}

// New prepares the app. It reads the host and changes nothing on it, except for a
// decision that its boot service was still owed.
func New(o Options) (*Server, error) {
	if err := os.MkdirAll(o.DataDir, 0o700); err != nil {
		return nil, err
	}
	s := &Server{opt: o, host: o.Host, hub: newHub()}
	if o.ReadOnly {
		s.host = host.ReadOnly(o.Host)
	}
	var err error
	if s.store, err = config.Open(o.DataDir); err != nil {
		return nil, err
	}
	s.store.Host = boot.Copy(s.host, o.Self)
	if err := s.follow(); err != nil { // the app is worth having all the same
		log.Printf("The data directory cannot be written / No se puede escribir en la carpeta de datos: %v", err)
	}
	var generated string
	if s.auth, generated, err = newAuth(o.DataDir, o.Password); err != nil {
		return nil, err
	}
	if generated != "" && !o.Open {
		log.Printf("First start. Password for the web UI / contraseña de la interfaz web: %s", generated)
	}
	if s.fw, err = firmware.New(s.host, filepath.Join(o.DataDir, "firmware"), s.store); err != nil {
		return nil, err
	}
	s.fw.Client = fetch.New(o.Version, nil)
	if s.host.Info().Simulated {
		s.fw.Client = fetch.New(o.Version, nobody{})
	}
	if o.Prepare != nil {
		if err := o.Prepare(s.fw, s.store); err != nil {
			return nil, err
		}
	}
	s.state = &stateCache{s: s}
	s.hub.after = s.state.drop
	s.logs = logs.NewReader(s.host, s.did)
	audit := filepath.Join(o.DataDir, "audit.jsonl")
	s.engine = plan.NewEngine(s.host, audit, func() { s.hub.jobChanged(s.engine) })
	s.local = plan.NewEngine(s.host, audit, func() { s.hub.jobChanged(s.local) })
	s.downloads, err = downloads.New(downloads.Options{
		Dir: filepath.Join(o.DataDir, "downloads"), Host: s.host, Firmware: s.fw, Client: s.fw.Client, Engine: s.local, Cards: s.state.cards,
		Known: func(gpus []*model.GPU) map[string]*model.FirmwareState {
			return s.fw.Within(context.Background(), gpus, 24*time.Hour, answerIn)
		},
		Mode: func() (string, bool) {
			c := s.store.Get().Settings
			return cmp.Or(c.Downloads, o.Downloads, downloads.Auto), c.IntelNews
		},
		Changed: func() { s.hub.send("downloads", nil) },
		Demo:    s.host.Info().Simulated,
	})
	if err != nil {
		return nil, err
	}
	s.tele = telemetry.New(s.host, s.state.cards, func() config.Settings { return s.store.Get().Settings })
	s.tele.Skip = s.fw.Flashing
	if !s.host.Info().ReadOnly && s.host.Info().Problem == "" && !boot.Recovery(s.host) {
		s.hold = tuning.NewHolder(s.host, s.tuned, func(g *model.GPU) *model.Profile { return s.fw.State(context.Background(), g, false).Profile })
		s.tele.Close, s.tele.Seen = s.hold.Wants, s.hold.See
	}
	if h, ok := s.host.(interface {
		Past(time.Time) []*model.Sample
	}); ok {
		s.tele.Backfill(h.Past(time.Now()))
	}
	return s, nil
}

// tuned returns a card and what is saved for it.
func (s *Server) tuned(bdf string) (*model.GPU, *config.Card) {
	for _, g := range s.state.cards() {
		if g.BDF == bdf {
			return g, s.store.Card(g)
		}
	}
	return nil, nil
}

// follow makes the store agree with the boot service of this host. The app may have
// been started with another data directory, or a second one may be changing things.
func (s *Server) follow() error {
	cards, err := s.store.Follow()
	if len(cards) > 0 {
		log.Printf("The settings of %[1]s have been taken from the boot service of this machine / "+
			"Los ajustes de %[1]s se han tomado del servicio de arranque de este equipo", strings.Join(cards, ", "))
	}
	return err
}

// Run serves until the context ends, then waits for the job in progress: the
// process must not die while a card's firmware is being written.
func (s *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.opt.Listen)
	if err != nil {
		return err
	}
	return s.serve(ctx, ln)
}

func (s *Server) serve(ctx context.Context, ln net.Listener) error {
	defer ln.Close()
	scheme := "http"
	if s.opt.TLS {
		cert, err := certificate(s.opt.DataDir)
		if err != nil {
			return err
		}
		ln, scheme = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}), "https"
	}
	srv := &http.Server{Handler: s.Handler(), ReadTimeout: 30 * time.Second, WriteTimeout: 5 * time.Minute, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	var connections atomic.Int32
	srv.ConnState = func(c net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			if connections.Add(1) > 256 {
				_ = c.Close()
			}
		case http.StateClosed, http.StateHijacked:
			connections.Add(-1)
		}
	}
	srv.RegisterOnShutdown(s.hub.close)
	work, stop := context.WithCancel(context.Background())
	defer stop()
	go s.tele.Run(work)
	go s.watch(work)
	go s.downloads.Run(work)
	log.Printf("Cefiro GPU Manager %s listening on %s://%s", s.opt.Version, scheme, ln.Addr())
	log.Print(s.mode())
	var err error
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	select {
	case err = <-failed:
		// A permanent listener error must drain in-flight jobs too.
	case <-ctx.Done():
	}
	s.engine.Stop()
	s.local.Stop()
	if s.engine.Busy() {
		log.Print("a change is in progress: waiting for it to finish before stopping")
	}
	err = errors.Join(err, s.engine.WaitIdle(context.Background()))
	s.hold.Release()
	end, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stop() // a download that nobody asked for starts again another day, if it is told to stop
	for _, j := range s.local.Jobs() {
		if j.Status == plan.Running {
			_ = s.local.Cancel(j.ID)
		}
	}
	_ = s.local.WaitIdle(end)
	s.downloads.Wait(end)
	if e := srv.Shutdown(end); errors.Is(e, context.DeadlineExceeded) {
		srv.Close() // somebody was still downloading something from here
	} else {
		err = errors.Join(err, e)
	}
	return err
}

// nobody is the internet of the demo.
type nobody struct{}

func (nobody) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("the demo asks nobody")
}

// mode says in the log what this server may do to the machine.
func (s *Server) mode() string {
	switch i := s.host.Info(); {
	case i.ReadOnly:
		return "Read-only: nothing on this machine will be changed / Solo mirar: no se cambiará nada en este equipo"
	case i.Simulated:
		return "Demo: the machine is simulated / Demo: la máquina es simulada"
	}
	return "Changes to this machine are allowed / Se permiten cambios en este equipo"
}

// watch tells the browsers when the machine changes under them.
func (s *Server) watch(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if s.hub.viewers() > 0 && !s.engine.Busy() && s.state.refresh() {
				s.hub.send("state", nil)
			}
		}
	}
}

// Handler is the whole HTTP interface.
func (s *Server) Handler() http.Handler {
	api := http.NewServeMux()
	s.routes(api)
	private := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.opt.Open && !s.auth.valid(r) {
			reply(w, http.StatusUnauthorized, errorBody{Error: textUnauthorized})
			return
		}
		// Only authenticated uploads need a longer body deadline.
		if r.Method == http.MethodPost && r.URL.Path == "/api/firmware/images" {
			rc := http.NewResponseController(w)
			_ = rc.SetReadDeadline(time.Now().Add(15 * time.Minute))
			_ = rc.SetWriteDeadline(time.Now().Add(20 * time.Minute))
		}
		api.ServeHTTP(w, r)
	})
	mux := http.NewServeMux()
	mux.Handle("/api/", private)
	mux.HandleFunc("GET /api/session", s.getSession)
	mux.HandleFunc("POST /api/login", s.postLogin)
	mux.HandleFunc("POST /api/logout", s.postLogout)
	mux.HandleFunc("GET /metrics", s.getMetrics)
	// For a VM, which has no session: whoever has the link takes that file and nothing else.
	mux.Handle("GET /d/{code}", s.downloads)
	mux.Handle("GET /d/{code}/{file}", s.downloads)
	mux.Handle("/", s.static()) // "GET /" would clash with "/api/"
	next := http.NewCrossOriginProtection().Handler(mux)
	names := map[string]bool{"localhost": true}
	add := func(name string) {
		if name != "" {
			names[strings.ToLower(strings.TrimSuffix(name, "."))] = true
		}
	}
	name, _ := os.Hostname()
	add(name)
	bind, _, _ := net.SplitHostPort(s.opt.Listen)
	add(bind)
	for _, v := range strings.Split(s.opt.AllowedHosts, ",") {
		add(strings.TrimSpace(v))
	}
	return headers(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.Host
		if n, _, err := net.SplitHostPort(name); err == nil {
			name = n
		}
		name = strings.TrimSuffix(strings.ToLower(name), ".")
		if net.ParseIP(strings.Trim(name, "[]")) == nil && !names[name] {
			http.Error(w, "Unexpected host", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	}))
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// static serves the UI. Unknown paths get index.html: the UI does its own routing.
func (s *Server) static() http.Handler {
	files := http.FileServerFS(s.opt.UI)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p := r.URL.Path[1:]
		if i, err := fs.Stat(s.opt.UI, p); p == "" || err != nil || i.IsDir() {
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, s.opt.UI, "index.html")
			return
		}
		if len(p) > 7 && p[:7] == "assets/" { // names carry a hash of the content
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":{"es":%q,"en":%q}}`, err, err), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	w.Write(b)
}
