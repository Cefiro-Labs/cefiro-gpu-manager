package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/downloads"
	"cefiro-gpu-manager/internal/fetch"
)

func downloadsOf(t *testing.T, web string, call func(method, path, body string) (int, string)) (s downloads.State) {
	t.Helper()
	code, b := call("GET", "/api/downloads", "")
	if code != 200 {
		t.Fatalf("%s: %d %s", web, code, b)
	}
	if err := json.Unmarshal([]byte(b), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDownloads(t *testing.T) {
	web, c, s := start(t, func(o *Options) { o.Open = true; o.Downloads = "notify" })
	ask := func(method, path, body string) (int, string) { return call(t, c, method, web.URL+path, body) }
	if d := downloadsOf(t, web.URL, ask); d.Mode != "notify" || len(d.Drivers) < 2 || !d.Drivers[0].Have || len(d.VMs) != 2 || d.System == nil {
		t.Errorf("%+v", d)
	}
	for body, want := range map[string]int{`{"downloads":"always"}`: 400, `{"downloads":"off","intelNews":true}`: 204} {
		if code, b := ask("PUT", "/api/config/settings", body); code != want {
			t.Errorf("%s: %d %s", body, code, b)
		}
	}
	if d := downloadsOf(t, web.URL, ask); d.Mode != "off" || s.store.Get().Settings.AlertTempC != config.Defaults().Settings.AlertTempC {
		t.Errorf("what the person chose does not count: %+v", d.Mode)
	}
	if code, _ := ask("POST", "/api/downloads/look", ""); code != 400 {
		t.Errorf("the demo asks somebody: %d", code)
	}

	// The link, for a VM that has no session.
	id := downloadsOf(t, web.URL, ask).Drivers[0].ID
	if code, b := ask("POST", "/api/downloads/drivers/"+id+"/link", ""); code != 204 {
		t.Fatalf("%d %s", code, b)
	}
	l := downloadsOf(t, web.URL, ask).Drivers[0].Link
	s.opt.Open = false
	if code, _ := ask("GET", "/api/downloads", ""); code != 401 {
		t.Errorf("the list without a session: %d", code)
	}
	for path, want := range map[string]int{"/d/" + l.Code: 200, "/d/" + l.Code + "/driver.exe": 200, "/d/nothing": 404} {
		if code, b := ask("GET", path, ""); code != want || strings.Contains(b, "<!doctype") {
			t.Errorf("%s: %d %s", path, code, b)
		}
	}
	s.opt.Open = true
	if code, _ := ask("DELETE", "/api/downloads/drivers/"+id+"/link", ""); code != 204 {
		t.Error(code)
	}
	if code, _ := ask("GET", "/d/"+l.Code, ""); code != 404 {
		t.Error("the link still works")
	}
	if code, _ := ask("DELETE", "/api/downloads/drivers/"+id, ""); code != 204 {
		t.Error(code)
	}
	if code, b := ask("POST", "/api/plans", `{"kind":"driver.fetch","source":"`+id+`"}`); code != 200 || !strings.Contains(b, `"driver.fetch"`) {
		t.Errorf("%d %s", code, b)
	}
}

// Cefiro says in the diagnosis whether it can look for new firmware.
func TestDownloadsInTheDiagnosis(t *testing.T) {
	web, c, _ := start(t, func(o *Options) { o.Open = true })
	said := func() (out string) {
		for _, k := range checks(t, web.URL, c) {
			if k.ID == "app.downloads" {
				out += k.Status + " " + k.Area
			}
		}
		return out
	}
	if got := said(); got != "ok app" {
		t.Error(got)
	}
	if code, _ := call(t, c, "PUT", web.URL+"/api/config/settings", `{"downloads":"off"}`); code != 204 {
		t.Fatal(code)
	}
	if got := said(); got != "" {
		t.Errorf("turned off, there is nothing to say: %s", got)
	}
}

// Nobody makes the demo download anything.
func TestDemoDownloadsNothing(t *testing.T) {
	web, c, s := start(t, func(o *Options) { o.Open = true })
	code, b := call(t, c, "POST", web.URL+"/api/plans", `{"kind":"firmware.fetch","source":"lvfs-21.1180"}`)
	var p struct{ ID string }
	if err := json.Unmarshal([]byte(b), &p); code != 200 || err != nil || !strings.Contains(b, `"demo"`) {
		t.Fatalf("%d %s", code, b)
	}
	if code, b := call(t, c, "POST", web.URL+"/api/plans/"+p.ID+"/apply", `{}`); code != 409 {
		t.Errorf("%d %s", code, b)
	}
	if _, _, err := s.fw.Client.Get(context.Background(), "https://fwupd.org/x", func(string) bool { return true }, 1, fetch.Seen{}); err == nil || !strings.Contains(err.Error(), "the demo asks nobody") {
		t.Error(err)
	}
}

// A VM that is still taking a driver does not make stopping Cefiro look like a failure.
func TestStopWithSomebodyDownloading(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	_, _, s := start(t, func(o *Options) { o.Open = true; o.Listen = addr })
	d := s.downloads.State(context.Background()).Drivers[0]
	if err := s.downloads.Share(d.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(s.opt.DataDir, "downloads", d.File), 500<<20); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	end := make(chan error, 1)
	go func() { end <- s.Run(ctx) }()
	var conn net.Conn
	for range 100 {
		if conn, err = net.Dial("tcp", addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /d/%s HTTP/1.1\r\nHost: %s\r\n\r\n", s.downloads.State(ctx).Drivers[0].Link.Code, addr)
	if _, err := conn.Read(make([]byte, 100)); err != nil { // and no more
		t.Fatal(err)
	}
	stop()
	select {
	case err := <-end:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("it does not stop")
	}
}
