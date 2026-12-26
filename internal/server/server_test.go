package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
	"cefiro-gpu-manager/internal/telemetry"
)

const pass = "correct horse"

func start(t *testing.T, change func(*Options)) (*httptest.Server, *http.Client, *Server) {
	t.Helper()
	o := Options{DataDir: t.TempDir(), Password: pass, Version: "test", Host: sim.Demo(model.Proxmox),
		UI: fstest.MapFS{"index.html": {Data: []byte("<!doctype html>ui")}, "assets/a.js": {Data: []byte("1")}}}
	if change != nil {
		change(&o)
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	jar, _ := cookiejar.New(nil)
	return web, &http.Client{Jar: jar}, s
}

func call(t *testing.T, c *http.Client, method, url, body string, head ...string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(head); i += 2 {
		r.Header.Set(head[i], head[i+1])
	}
	a, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Body.Close()
	b, _ := io.ReadAll(a.Body)
	return a.StatusCode, string(b)
}

func TestNothingWithoutLoggingIn(t *testing.T) {
	web, c, _ := start(t, nil)
	for _, p := range []string{"GET /api/state", "GET /api/events", "GET /api/config", "GET /api/audit", "GET /api/bundle", "GET /api/jobs", "GET /metrics",
		"GET /api/gpus/0000:03:00.0/firmware", "POST /api/plans", "POST /api/firmware/images?name=x", "POST /api/password", "DELETE /api/firmware/images/ab", "GET /api/none"} {
		m, u, _ := strings.Cut(p, " ")
		if code, _ := call(t, c, m, web.URL+u, "{}"); code != http.StatusUnauthorized {
			t.Errorf("%s answered %d", p, code)
		}
	}
	if code, b := call(t, c, "GET", web.URL+"/api/session", ""); code != 200 || strings.TrimSpace(b) != `{"authenticated":false}` {
		t.Errorf("session: %d %s", code, b)
	}
	if code, _ := call(t, c, "POST", web.URL+"/", "x"); code != http.StatusMethodNotAllowed {
		t.Errorf("POST / answered %d", code)
	}
	if code, b := call(t, c, "GET", web.URL+"/monitor", ""); code != 200 || !strings.Contains(b, "ui") {
		t.Errorf("the UI is not served: %d", code)
	}
}

func TestLoginThrottleAndCrossSite(t *testing.T) {
	web, c, _ := start(t, nil)
	if code, _ := call(t, c, "POST", web.URL+"/api/login", `{"password":"`+pass+`"}`, "Origin", "http://evil.example", "Sec-Fetch-Site", "cross-site"); code != http.StatusForbidden {
		t.Errorf("a cross-site login answered %d", code)
	}
	for range 5 {
		if code, _ := call(t, c, "POST", web.URL+"/api/login", `{"password":"nope"}`); code != http.StatusUnauthorized {
			t.Errorf("wrong password: %d", code)
		}
	}
	if code, b := call(t, c, "POST", web.URL+"/api/login", `{"password":"`+pass+`"}`); code != http.StatusTooManyRequests || !strings.Contains(b, "retryAfter") {
		t.Errorf("no throttle: %d %s", code, b)
	}
}

// Many tries sent at once are still tries: only five get to the check.
func TestLoginBurst(t *testing.T) {
	web, c, s := start(t, nil)
	var mu sync.Mutex
	var wg sync.WaitGroup
	got := map[int]int{}
	for range 40 {
		wg.Go(func() {
			code, _ := call(t, c, "POST", web.URL+"/api/login", `{"password":"nope nope nope"}`)
			mu.Lock()
			got[code]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if got[http.StatusUnauthorized] != 5 || got[http.StatusTooManyRequests] != 35 {
		t.Errorf("answers: %v", got)
	}
	s.auth.attempt("192.0.2.7", time.Now())
	if w := s.auth.attempt("192.0.2.7", time.Now()); w != 0 {
		t.Errorf("another address has to wait %s", w)
	}
}

// While a password is checked the others wait, and give up when their browser
// leaves.
func TestOnePasswordAtATime(t *testing.T) {
	_, _, s := start(t, func(o *Options) { o.Open = true })
	end, err := s.auth.turn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	for path, body := range map[string]string{"/api/login": `{"password":"` + pass + `"}`, "/api/password": `{"current":"` + pass + `","next":"another one entirely"}`} {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", "http://localhost"+path, strings.NewReader(body)))
		if w.Code < 400 || ctx.Err() == nil {
			t.Errorf("%s did not wait: %d", path, w.Code)
		}
		cancel()
	}
	if !s.auth.check(pass) {
		t.Error("the password changed")
	}
}

// The variable sets the password when it is new or changes, not at every start.
func TestVariableDoesNotUndoAChange(t *testing.T) {
	const a, b, c = "from the variable", "from the web page", "another variable"
	for _, first := range []string{"new", "before this was noted"} {
		dir := t.TempDir()
		open := func(variable, want string) *auth {
			t.Helper()
			x, _, err := newAuth(dir, variable)
			if err != nil {
				t.Fatal(err)
			}
			if !x.check(want) {
				t.Errorf("%s: with the variable %q the password is not %q", first, variable, want)
			}
			return x
		}
		x := open(a, a)
		api := x.stored.APIToken
		if first != "new" { // an auth.json of an earlier version
			x.stored.Variable = hashed{}
			if err := x.set(a, false); err != nil {
				t.Fatal(err)
			}
			x = open(a, a)
		}
		if err := x.set(b, false); err != nil {
			t.Fatal(err)
		}
		open(a, b)
		open(a, b)
		open("", b)
		if x = open(c, c); x.stored.APIToken != api {
			t.Errorf("%s: the metrics token changed", first)
		}
	}
}

// withToken is the UI: it sends the token of its session.
type withToken struct{ token string }

func (w withToken) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(tokenHeader, w.token)
	return http.DefaultTransport.RoundTrip(r)
}

func login(t *testing.T, url string, c *http.Client) {
	t.Helper()
	code, b := call(t, c, "POST", url+"/api/login", `{"password":"`+pass+`"}`)
	var a struct{ Token string }
	if err := json.Unmarshal([]byte(b), &a); code != http.StatusOK || err != nil || a.Token == "" {
		t.Fatalf("login: %d %v %s", code, err, b)
	}
	c.Transport = withToken{a.Token}
}

// browser is a cookie jar that follows the rule Go's does not: a page without
// HTTPS cannot replace a cookie that was set as Secure. The port does not count.
type browser struct{ *cookiejar.Jar }

func (b browser) SetCookies(u *url.URL, cs []*http.Cookie) {
	locked := *u
	locked.Scheme = "https"
	b.Jar.SetCookies(u, slices.DeleteFunc(slices.Clone(cs), func(c *http.Cookie) bool {
		same := func(o *http.Cookie) bool { return o.Name == c.Name }
		return u.Scheme == "http" && slices.ContainsFunc(b.Cookies(&locked), same) && !slices.ContainsFunc(b.Cookies(u), same)
	}))
}

// Who tries HTTPS and turns it off again must be able to log in as before.
func TestLoginAfterTurningHTTPSOff(t *testing.T) {
	plain, _, s := start(t, func(o *Options) { o.AllowedHosts = "host.test" })
	secure := httptest.NewTLSServer(s.Handler())
	t.Cleanup(secure.Close)
	jar, _ := cookiejar.New(nil)
	// By name: a loopback address counts as secure without HTTPS.
	c := &http.Client{Jar: browser{jar}, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, strings.Replace(addr, "host.test", "127.0.0.1", 1))
		}}}
	t.Cleanup(c.CloseIdleConnections)
	without, with := strings.Replace(plain.URL, "127.0.0.1", "host.test", 1), strings.Replace(secure.URL, "127.0.0.1", "host.test", 1)
	asks := func(url string, want bool) {
		t.Helper()
		if _, a := call(t, c, "GET", url+"/api/session", ""); strings.Contains(a, `"authenticated":true`) != want {
			t.Errorf("%s: %s", url, a)
		}
	}
	for _, url := range []string{without, with, without} {
		if code, a := call(t, c, "POST", url+"/api/login", `{"password":"`+pass+`"}`); code != http.StatusOK {
			t.Fatalf("login: %d %s", code, a)
		}
		asks(url, true)
	}
	for _, url := range []string{with, without} {
		asks(url, true)
		call(t, c, "POST", url+"/api/logout", "")
		asks(url, false)
	}
}

// Other web servers on this address get the cookie too: with it alone they can
// look, and nothing else.
func TestCookieAloneChangesNothing(t *testing.T) {
	web, c, _ := start(t, nil)
	login(t, web.URL, c)
	mine, theirs := c.Transport, &http.Client{Jar: c.Jar}
	other := &http.Client{}
	other.Jar, _ = cookiejar.New(nil)
	login(t, web.URL, other)
	for name, x := range map[string]*http.Client{"no token": theirs, "made-up token": {Jar: c.Jar, Transport: withToken{"x"}}, "token of another session": {Jar: c.Jar, Transport: other.Transport}} {
		for _, p := range []string{"POST /api/plans", "POST /api/plans/x/apply", "POST /api/jobs/x/cancel", "POST /api/password", "PUT /api/config/settings", "POST /api/firmware/images?name=x",
			"DELETE /api/firmware/images/ab", "POST /api/gpus/0000:03:00.0/firmware/protect", "POST /api/demo/reboot"} {
			m, u, _ := strings.Cut(p, " ")
			if code, _ := call(t, x, m, web.URL+u, "{}"); code != http.StatusUnauthorized {
				t.Errorf("%s: %s answered %d", name, p, code)
			}
		}
	}
	if code, b := call(t, theirs, "GET", web.URL+"/api/session", ""); code != 200 || strings.Contains(b, mine.(withToken).token) || strings.Contains(b, `"token"`) {
		t.Errorf("the session gives the token away: %d %s", code, b)
	}
	if code, _ := call(t, theirs, "GET", web.URL+"/api/state", ""); code != 200 {
		t.Errorf("the cookie does not let look: %d", code)
	}
	plan := `{"kind":"sriov.disable","gpu":"0000:03:00.0"}`
	if code, b := call(t, c, "POST", web.URL+"/api/plans", plan); code != 200 {
		t.Errorf("the UI cannot work: %d %s", code, b)
	}
	if code, _ := call(t, theirs, "POST", web.URL+"/api/logout", ""); code != http.StatusNoContent {
		t.Errorf("logout without the token: %d", code)
	}
	if code, _ := call(t, c, "GET", web.URL+"/api/state", ""); code != http.StatusUnauthorized {
		t.Errorf("the session survived the logout: %d", code)
	}

	web, c, _ = start(t, func(o *Options) { o.Open = true })
	if code, b := call(t, c, "POST", web.URL+"/api/plans", plan); code != 200 {
		t.Errorf("the demo asks for something: %d %s", code, b)
	}
}

func TestStartupSaysWhatItMayDo(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	for _, readOnly := range []bool{true, false} {
		_, _, s := start(t, func(o *Options) { o.Listen, o.ReadOnly = "127.0.0.1:0", readOnly })
		out.Reset()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := s.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "Read-only") != readOnly || strings.Contains(out.String(), "Solo mirar") != readOnly {
			t.Errorf("read-only %t: %s", readOnly, out.String())
		}
	}
}

func TestCertificate(t *testing.T) {
	for _, c := range []struct{ there, missing string }{{"tls.crt", "tls.key"}, {"tls.key", "tls.crt"}} {
		dir := t.TempDir()
		f := filepath.Join(dir, c.there)
		if err := os.WriteFile(f, []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := certificate(dir); err == nil || !strings.Contains(err.Error(), c.missing+" is missing") {
			t.Errorf("only %s: %v", c.there, err)
		}
		if b, _ := os.ReadFile(f); string(b) != "mine" {
			t.Errorf("%s was overwritten", c.there)
		}
		if _, err := os.Stat(filepath.Join(dir, c.missing)); err == nil {
			t.Errorf("%s was created", c.missing)
		}
	}
	dir := t.TempDir()
	first, err := certificate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := certificate(dir); err != nil || !bytes.Equal(first.Certificate[0], again.Certificate[0]) {
		t.Errorf("the certificate is not kept: %v", err)
	}
}

// A page that asks for something else must not hide from the rest that the
// machine changed.
func TestChangesAreAnnounced(t *testing.T) {
	web, c, s := start(t, nil)
	login(t, web.URL, c)
	s.state.refresh()
	if s.state.refresh() {
		t.Error("news without a change")
	}
	s.host.(*sim.Host).PowerVMs(false)
	s.state.drop()
	if code, _ := call(t, c, "GET", web.URL+"/api/gpus/0000:03:00.0/history", ""); code != 200 {
		t.Fatalf("history: %d", code)
	}
	if !s.state.refresh() {
		t.Error("the VMs were shut down and the browsers are not told")
	}
	if s.state.refresh() {
		t.Error("the same change is told twice")
	}
}

// Installing the boot service does not bring the VFs back: only the mode does,
// and the diagnosis has to say so.
func TestDoctorAfterInstallingTheService(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	web, c, s := start(t, func(o *Options) { o.Self = boot.Self{Binary: self} })
	s.host.(*sim.Host).Set("/etc/pve/qemu-server/101.conf", "name: win11-desktop\nonboot: 1\nhostpci0: 0000:03:00.1,pcie=1\n")
	login(t, web.URL, c)
	statuses := func() map[string]string {
		s.state.drop()
		_, b := call(t, c, "GET", web.URL+"/api/doctor", "")
		var cs []model.Check
		if err := json.Unmarshal([]byte(b), &cs); err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, k := range cs {
			if k.GPU == "" || k.GPU == "0000:03:00.0" {
				m[k.ID] = k.Status
			}
		}
		return m
	}
	carryOut(t, web.URL, c, `{"kind":"boot.service","install":true}`)
	if m := statuses(); m["guests.order"] != "warn" || m["boot.service"] != "" || m["boot.pending"] != "warn" {
		t.Errorf("with the service alone: %v", m)
	}
	carryOut(t, web.URL, c, `{"kind":"boot.mode","gpu":"0000:03:00.0","mode":"sriov"}`)
	if m := statuses(); m["guests.order"] != "ok" || m["boot.service"] != "ok" || m["boot.pending"] != "" {
		t.Errorf("with the mode: %v", m)
	}
}

// A script of the owner splits the card when it wants, and the service is only there
// for the tuning: neither the diagnosis nor a plan can promise VFs in time.
func TestAScriptSplitsTheCard(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := sim.New(sim.Options{Kernel: "6.17", Cards: []sim.CardOptions{sim.B50(3)}})
	h.Set("/etc/pve/qemu-server/101.conf", "name: a\nonboot: 1\nhostpci0: 0000:03:00.1,pcie=1\n")
	h.Set("/etc/cron.d/arc", "@reboot root sleep 60; echo 4 > /sys/bus/pci/devices/0000:03:00.0/sriov_numvfs\n")
	web, c, s := start(t, func(o *Options) { o.Self, o.Host = boot.Self{Binary: self}, h })
	login(t, web.URL, c)
	carryOut(t, web.URL, c, `{"kind":"tuning.apply","gpu":"0000:03:00.0","tuning":{"powerCap":60}}`)
	carryOut(t, web.URL, c, `{"kind":"boot.service","install":true}`)
	const split = `{"kind":"sriov.apply","gpu":"0000:03:00.0","sriov":{"vfs":[{"vramMib":4096,"quantumMs":16,"timeoutUs":16000,"driver":"vfio-pci"}],"hostQuantumMs":16,"hostTimeoutUs":16000}}`
	promise := func() bool {
		b, _ := json.Marshal(carryOut(t, web.URL, c, split).AfterDo)
		return strings.Contains(string(b), "The partitions will come back by themselves")
	}
	if promise() {
		t.Error("the plan promises that the service brings the VFs back")
	}
	s.state.drop()
	if st := s.state.get(); st.Boot.Cards[0].Next != model.ModeSRIOV || !st.Boot.Service.Enabled {
		t.Fatalf("not the case: %+v", st.Boot)
	}
	_, b := call(t, c, "GET", web.URL+"/api/doctor", "")
	if strings.Contains(b, `"guests.order"`) {
		t.Errorf("the diagnosis tells when the VFs will be there: %s", b)
	}
}

func TestSessionAndToken(t *testing.T) {
	web, c, s := start(t, nil)
	login(t, web.URL, c)
	code, b := call(t, c, "GET", web.URL+"/api/state", "")
	var st model.State
	if err := json.Unmarshal([]byte(b), &st); code != 200 || err != nil || len(st.GPUs) != 2 || st.GPUs[0].Model != "Arc Pro B50" {
		t.Fatalf("state: %d %v %s", code, err, b)
	}
	if code, _ := call(t, c, "GET", web.URL+"/api/gpus/..%2f..%2fetc/firmware", ""); code != http.StatusNotFound {
		t.Errorf("a made-up address answered %d", code)
	}
	if code, _ := call(t, &http.Client{}, "GET", web.URL+"/metrics", "", "Authorization", "Bearer "+s.auth.stored.APIToken); code != 200 {
		t.Errorf("the token does not open /metrics: %d", code)
	}
	if code, _ := call(t, &http.Client{}, "GET", web.URL+"/api/state", "", "Authorization", "Bearer "+s.auth.stored.APIToken); code != http.StatusUnauthorized {
		t.Errorf("the metrics token opened the API: %d", code)
	}
	if code, _ := call(t, c, "POST", web.URL+"/api/logout", ""); code != http.StatusNoContent {
		t.Error("logout failed")
	}
	if code, _ := call(t, c, "GET", web.URL+"/api/state", ""); code != http.StatusUnauthorized {
		t.Errorf("the session survived the logout: %d", code)
	}
}

func TestListsAreNeverNull(t *testing.T) {
	web, c, _ := start(t, nil)
	login(t, web.URL, c)
	for _, p := range []string{"audit", "jobs", "firmware/images", "firmware/sources", "doctor", "gpus/0000:03:00.0/presets", "gpus/0000:03:00.0/backups"} {
		if code, b := call(t, c, "GET", web.URL+"/api/"+p, ""); code != 200 || !strings.HasPrefix(b, "[") {
			t.Errorf("%s: %d %.80s", p, code, b)
		}
	}
}

// carryOut asks for a plan, accepts all its warnings and waits for the end.
func carryOut(t *testing.T, web string, c *http.Client, request string) *plan.Plan {
	t.Helper()
	code, b := call(t, c, "POST", web+"/api/plans", request)
	var p plan.Plan
	if err := json.Unmarshal([]byte(b), &p); code != 200 || err != nil {
		t.Fatalf("%s: %d %v %s", request, code, err, b)
	}
	acks := []string{}
	for _, n := range p.Notices {
		if n.Ack {
			acks = append(acks, n.Code)
		}
	}
	a, _ := json.Marshal(plan.Approval{Acks: acks})
	code, b = call(t, c, "POST", web+"/api/plans/"+p.ID+"/apply", string(a))
	var j plan.Job
	for json.Unmarshal([]byte(b), &j); code == 200 && j.Status == plan.Running; json.Unmarshal([]byte(b), &j) {
		time.Sleep(10 * time.Millisecond)
		code, b = call(t, c, "GET", web+"/api/jobs/"+j.ID, "")
	}
	if code != 200 || j.Status != plan.Done {
		t.Fatalf("%s: %d %s", request, code, b)
	}
	return &p
}

func TestBackupDownload(t *testing.T) {
	web, c, s := start(t, nil)
	s.host.(*sim.Host).Fake.Step = 0
	login(t, web.URL, c)
	carryOut(t, web.URL, c, `{"kind":"firmware.backup","gpu":"0000:03:00.0"}`)
	var names []string
	_, b := call(t, c, "GET", web.URL+"/api/gpus/0000:03:00.0/backups", "")
	if json.Unmarshal([]byte(b), &names); len(names) != 1 {
		t.Fatalf("backups: %s", b)
	}
	if code, b := call(t, c, "GET", web.URL+"/api/gpus/0000:03:00.0/backups/"+names[0], ""); code != 200 || !strings.HasPrefix(b, "PK") {
		t.Errorf("download: %d %.20q", code, b)
	}
	for _, p := range []string{"0000:43:00.0/backups/" + names[0], "0000:03:00.0/backups/..%2f..%2fauth.json", "..%2f..%2f/backups/auth.json", "*/backups/" + names[0]} {
		if code, _ := call(t, c, "GET", web.URL+"/api/gpus/"+p, ""); code != http.StatusNotFound {
			t.Errorf("%s answered %d", p, code)
		}
	}
	if code, _ := call(t, &http.Client{}, "GET", web.URL+"/api/gpus/0000:03:00.0/backups/"+names[0], ""); code != http.StatusUnauthorized {
		t.Errorf("a stranger got %d", code)
	}
}

// What a plan says about restarts depends on whether the boot service is there. It
// brings the VFs back only in that mode: without it, who splits the card is a script.
func TestRemembered(t *testing.T) {
	const split = model.ModeSRIOV
	st := &model.State{Boot: model.BootState{Cards: []model.BootCard{{BDF: "a", Next: split}, {BDF: "b", Next: model.ModeXe}}}}
	for _, c := range []struct {
		code, gpu string
		mode      model.Mode
		service   bool
		changed   bool
	}{{"persist", "a", split, false, false}, {"persist", "a", split, true, true}, {"persist", "a", "", true, false}, {"persist", "a", model.ModeXe, true, false}, {"persist", "b", split, true, false},
		{"not-persistent", "b", "", true, true}, {"not-persistent", "b", "", false, false}, {"other", "a", split, true, false}} {
		st.Boot.Service.Enabled = c.service
		for _, after := range []bool{false, true} {
			p, n := &plan.Plan{GPU: c.gpu}, []plan.Notice{{Code: c.code}}
			if after {
				p.AfterDo = n
			} else {
				p.Notices = n
			}
			if remembered(p, st, c.mode); (n[0].Title.ES != "") != c.changed {
				t.Errorf("%+v: %+v", c, n[0])
			}
		}
	}
}

func TestDemoActions(t *testing.T) {
	did := false
	web, c, _ := start(t, func(o *Options) { o.Demo = map[string]func(){"reboot": func() { did = true }} })
	login(t, web.URL, c)
	if code, _ := call(t, c, "POST", web.URL+"/api/demo/reboot", ""); code != http.StatusNoContent || !did {
		t.Errorf("reboot: %d %t", code, did)
	}
	if code, _ := call(t, c, "POST", web.URL+"/api/demo/other", ""); code != http.StatusBadRequest {
		t.Errorf("made-up action: %d", code)
	}
	web, c, _ = start(t, nil) // a real host
	login(t, web.URL, c)
	if code, _ := call(t, c, "POST", web.URL+"/api/demo/reboot", ""); code != http.StatusBadRequest {
		t.Errorf("outside the demo: %d", code)
	}
}

// A temperature to stay under lasts as long as Cefiro does, and what it does to the
// power limit is not taken for a decision of the person.
func TestHold(t *testing.T) {
	const bdf = "0000:03:00.0"
	web, c, s := start(t, nil)
	login(t, web.URL, c)
	watts := func() int64 {
		return host.ReadIntOr(s.host, "/sys/bus/pci/devices/"+bdf+"/hwmon/hwmon4/power1_cap", 0) / 1e6
	}
	at := time.Now()
	hot := func() {
		for range 20 {
			at = at.Add(5 * time.Second)
			s.hold.See(&model.Sample{T: at.UnixMilli(), BDF: bdf, Mode: telemetry.ModeLive, Temps: []model.Temp{{Key: "pkg", C: 85}}})
		}
	}
	if hot(); s.tele.Close(bdf) || watts() != 70 {
		t.Fatalf("held without asking: %d W", watts())
	}
	carryOut(t, web.URL, c, `{"kind":"tuning.apply","gpu":"`+bdf+`","tuning":{"holdTemp":65}}`)
	if hot(); !s.tele.Close(bdf) || watts() != 35 {
		t.Fatalf("not held: %d W", watts())
	}
	_, b := call(t, c, "GET", web.URL+"/api/gpus/"+bdf+"/tuning", "")
	var st model.TuningState
	if err := json.Unmarshal([]byte(b), &st); err != nil || st.PowerCap.Value != 70 || st.Hold.Value != 65 || len(st.Drift) != 0 {
		t.Errorf("%v %+v %+v", err, st.PowerCap, st.Hold)
	}
	if st.Guide == nil || len(st.Guide.Goals) != 4 || len(st.Guide.Needs["fan"]) == 0 {
		t.Errorf("%+v", st.Guide)
	}
	if s.hold.Release(); watts() != 70 {
		t.Errorf("left at %d W", watts())
	}
	_, _, s = start(t, func(o *Options) { o.ReadOnly = true })
	if s.hold != nil || s.tele.Close != nil {
		t.Error("read-only, and it would change the power limit")
	}
}

// Stopping the app gives the power back.
func TestStoppingGivesThePowerBack(t *testing.T) {
	const bdf = "0000:03:00.0"
	web, c, s := start(t, func(o *Options) { o.Listen = "127.0.0.1:0" })
	login(t, web.URL, c)
	carryOut(t, web.URL, c, `{"kind":"tuning.apply","gpu":"`+bdf+`","tuning":{"holdTemp":50,"powerCap":60}}`)
	ctx, stop := context.WithCancel(t.Context())
	end := make(chan error, 1)
	go func() { end <- s.Run(ctx) }()
	for i := range 20 {
		s.hold.See(&model.Sample{T: time.Now().Add(time.Duration(i) * 5 * time.Second).UnixMilli(), BDF: bdf, Mode: telemetry.ModeLive, Temps: []model.Temp{{Key: "pkg", C: 85}}})
	}
	file := "/sys/bus/pci/devices/" + bdf + "/hwmon/hwmon4/power1_cap"
	if w := host.ReadIntOr(s.host, file, 0) / 1e6; w >= 60 {
		t.Fatalf("not held: %d W", w)
	}
	stop()
	if err := <-end; err != nil {
		t.Error(err)
	}
	if w := host.ReadIntOr(s.host, file, 0) / 1e6; w != 60 {
		t.Errorf("left at %d W", w)
	}
}
