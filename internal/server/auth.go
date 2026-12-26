package server

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	tokenHeader = "X-Cefiro-GPU-Manager-Token"
	sessionLife = 7 * 24 * time.Hour
	iterations  = 600_000
	minPassword = 10
)

// auth guards the panel. Whoever gets in is root on the host, so there is no
// anonymous access and no default password.
type auth struct {
	file string
	// hashing is held while a password is checked. Each check keeps a core busy, so
	// strangers get one of them, not all.
	hashing chan struct{}

	mu       sync.Mutex
	stored   storedAuth
	sessions map[string]session // by the digest of their cookie
	fails    map[string]failure
	window   time.Time
	attempts int
}

type session struct {
	expires time.Time
	token   string // digest
}

// hashed is a password as it is stored.
type hashed struct {
	Salt []byte `json:"salt"`
	Hash []byte `json:"hash"`
}

type storedAuth struct {
	hashed
	// Variable is the last CEFIRO_GPU_MANAGER_PASSWORD applied. The variable only counts again
	// when it changes: otherwise every start would undo a change made in the UI.
	Variable hashed `json:"variable,omitzero"`
	// APIToken gives read access to /metrics.
	APIToken string `json:"apiToken"`
	// Generated is true while the password is the one printed at first start.
	Generated bool `json:"generated"`
}

type failure struct {
	last  time.Time
	count int
	until time.Time
}

// newAuth loads the credentials, or creates them. It returns the password only
// when it has just been generated.
func newAuth(dir, password string) (*auth, string, error) {
	a := &auth{file: filepath.Join(dir, "auth.json"), hashing: make(chan struct{}, 1), sessions: map[string]session{}, fails: map[string]failure{}}
	b, err := os.ReadFile(a.file)
	if err == nil {
		if err := json.Unmarshal(b, &a.stored); err != nil {
			return nil, "", errors.New(a.file + " is damaged: fix it or delete it to start over: " + err.Error())
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	}
	switch {
	case password != "":
		if len(password) < minPassword {
			return nil, "", errors.New("CEFIRO_GPU_MANAGER_PASSWORD must have at least 10 characters")
		}
		if a.stored.Variable.is(password) {
			if !a.check(password) {
				log.Print("The password in force is the one changed in the web UI, not CEFIRO_GPU_MANAGER_PASSWORD. To reset it, give the variable another value. / " +
					"La contraseña en vigor es la que cambiaste en la web, no CEFIRO_GPU_MANAGER_PASSWORD. Para restablecerla, pon otro valor en la variable.")
			}
			return a, "", nil
		}
		a.stored.Variable = newHashed(password)
		return a, "", a.set(password, false)
	case len(a.stored.Hash) > 0:
		return a, "", nil
	}
	password = strings.ToLower(rand.Text()[:20])
	return a, password, a.set(password, true)
}

func derive(password string, salt []byte) []byte {
	k, err := pbkdf2.Key(sha256.New, password, salt, iterations, 32)
	if err != nil {
		panic(err) // only with invalid constants
	}
	return k
}

func newHashed(password string) hashed {
	salt := make([]byte, 16)
	rand.Read(salt)
	return hashed{salt, derive(password, salt)}
}

func (h hashed) is(password string) bool {
	return len(h.Hash) > 0 && subtle.ConstantTimeCompare(derive(password, h.Salt), h.Hash) == 1
}

// set changes the password and ends every session.
func (a *auth) set(password string, generated bool) error {
	a.mu.Lock()
	s := a.stored
	a.mu.Unlock()
	s.hashed, s.Generated = newHashed(password), generated
	if s.APIToken == "" {
		s.APIToken = rand.Text()
	}
	b, _ := json.Marshal(s)
	if err := writePrivate(a.file, b); err != nil {
		return err
	}
	a.mu.Lock()
	a.stored, a.sessions = s, map[string]session{}
	a.mu.Unlock()
	return nil
}

func writePrivate(file string, b []byte) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(file)+"-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, file); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// turn waits until nobody else is checking a password. The caller must call end.
func (a *auth) turn(ctx context.Context) (end func(), err error) {
	select {
	case a.hashing <- struct{}{}:
		return func() { <-a.hashing }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (a *auth) check(password string) bool {
	a.mu.Lock()
	h := a.stored.hashed
	a.mu.Unlock()
	return h.is(password)
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		addr = addr.Unmap()
		if addr.Is6() {
			return netip.PrefixFrom(addr, 64).Masked().String()
		}
		return addr.String()
	}
	return h
}

// attempt counts one more try from an address, or returns how long it still has
// to wait. After five failures each one waits longer, up to five minutes.
func (a *auth) attempt(ip string, now time.Time) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.fails[ip]
	if now.Before(f.until) {
		return f.until.Sub(now)
	}
	if !now.Before(a.window) {
		a.window = now.Add(time.Minute)
		a.attempts = 0
		for key, v := range a.fails {
			if now.Sub(v.last) >= 10*time.Minute {
				delete(a.fails, key)
			}
		}
	}
	if a.attempts >= 60 {
		return a.window.Sub(now)
	}
	a.attempts++
	if now.Sub(f.last) >= 10*time.Minute {
		f = failure{}
	}
	f.last = now
	f.count++
	if f.count >= 5 {
		f.until = now.Add(min(time.Duration(1<<min(f.count-5, 10))*5*time.Second, 5*time.Minute))
	}
	a.fails[ip] = f
	return 0
}

// cookieName is another one with HTTPS. A browser does not let plain HTTP replace a
// cookie that HTTPS set, so with a single name nobody could log in after turning
// HTTPS off until the old cookie expired.
func cookieName(r *http.Request) string {
	if r.TLS != nil {
		return "cefiro_gpu_manager_session_tls"
	}
	return "cefiro_gpu_manager_session"
}

// login checks the password and opens a session. It returns the token of the
// session, or "" when it opened none.
func (a *auth) login(w http.ResponseWriter, r *http.Request, password string) (token string, wait time.Duration) {
	end, err := a.turn(r.Context())
	if err != nil {
		return "", 0
	}
	defer end()
	// Counted here, with the turn taken and before the check: of many tries sent at
	// once, the sixth must already find the door closed.
	ip, now := clientIP(r), time.Now()
	if wait = a.attempt(ip, now); wait > 0 || !a.check(password) {
		return "", wait
	}
	cookie, token := rand.Text()+rand.Text(), rand.Text()+rand.Text()
	a.mu.Lock()
	delete(a.fails, ip)
	for k, s := range a.sessions {
		if now.After(s.expires) {
			delete(a.sessions, k)
		}
	}
	a.sessions[digest(cookie)] = session{now.Add(sessionLife), digest(token)}
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName(r), Value: cookie, Path: "/", HttpOnly: true, Secure: r.TLS != nil,
		SameSite: http.SameSiteStrictMode, MaxAge: int(sessionLife.Seconds())})
	return token, 0
}

func digest(token string) string { h := sha256.Sum256([]byte(token)); return string(h[:]) }

// valid tells whether a request comes from an open session. The cookie is enough
// to look, but not to change anything: browsers also send it to every other web
// server on the same address, whatever its port. Only the UI has the token.
func (a *auth) valid(r *http.Request) bool {
	c, err := r.Cookie(cookieName(r))
	if err != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[digest(c.Value)]
	return ok && time.Now().Before(s.expires) &&
		(r.Method == http.MethodGet || subtle.ConstantTimeCompare([]byte(digest(r.Header.Get(tokenHeader))), []byte(s.token)) == 1)
}

func (a *auth) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName(r)); err == nil {
		a.mu.Lock()
		delete(a.sessions, digest(c.Value))
		a.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName(r), Path: "/", HttpOnly: true, MaxAge: -1, SameSite: http.SameSiteStrictMode})
}

// validToken accepts the API token, for Prometheus.
func (a *auth) validToken(r *http.Request) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	a.mu.Lock()
	want := a.stored.APIToken
	a.mu.Unlock()
	return ok && want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
