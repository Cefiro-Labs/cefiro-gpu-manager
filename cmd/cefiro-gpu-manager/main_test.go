package main

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
)

func TestSwitches(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	names := []string{"CEFIRO_GPU_MANAGER_READONLY", "CEFIRO_GPU_MANAGER_DEMO", "CEFIRO_GPU_MANAGER_TLS"}
	for _, c := range []struct {
		value string
		want  bool
		known bool
	}{
		{"1", true, true}, {"true", true, true}, {"Yes", true, true}, {"ON", true, true}, {" 1 ", true, true},
		{"", false, true}, {"0", false, true}, {"false", false, true}, {"no", false, true}, {"Off", false, true},
		{"si", false, false}, {"sí", false, false}, {"y", false, false}, {"2", false, false}, {`"1"`, false, false}, {"1 # solo mirar", false, false},
	} {
		for _, n := range names {
			t.Setenv(n, "")
		}
		out.Reset()
		t.Setenv("CEFIRO_GPU_MANAGER_READONLY", c.value)
		readOnly, demo, useTLS, err := switches()
		if err != nil || demo || useTLS || readOnly != (c.want || !c.known) {
			t.Errorf("CEFIRO_GPU_MANAGER_READONLY=%q: read-only %t, demo %t, tls %t, %v", c.value, readOnly, demo, useTLS, err)
		}
		if said := strings.Contains(out.String(), "CEFIRO_GPU_MANAGER_READONLY="+c.value); said == c.known {
			t.Errorf("CEFIRO_GPU_MANAGER_READONLY=%q: the log says %q", c.value, out.String())
		}
		for i, n := range names[1:] {
			t.Setenv("CEFIRO_GPU_MANAGER_READONLY", "")
			t.Setenv(n, c.value)
			_, demo, useTLS, err := switches()
			if got := []bool{demo, useTLS}[i]; got != c.want || (err == nil) != c.known {
				t.Errorf("%s=%q: %t, %v", n, c.value, got, err)
			}
			t.Setenv(n, "")
		}
	}
}

func TestDemoOf(t *testing.T) {
	for value, want := range map[string]string{"proxmox": "proxmox", " TrueNAS ": "truenas", "1": "", "": "", "0": "", "windows": ""} {
		t.Setenv("CEFIRO_GPU_MANAGER_DEMO", value)
		if got := demoOf(); string(got) != want {
			t.Errorf("%q: %q", value, got)
		}
		if _, demo, _, err := switches(); demo != (want != "" || value == "1") || (err != nil) != (value == "windows") {
			t.Errorf("%q: demo %t, %v", value, demo, err)
		}
	}
}

func TestDownloadsMode(t *testing.T) {
	log.SetOutput(new(bytes.Buffer))
	defer log.SetOutput(os.Stderr)
	for said, want := range map[string]string{"": "auto", "1": "auto", " Auto ": "auto", "notify": "notify", "off": "off", "0": "off", "no": "off", "notfy": "off"} {
		if got := downloadsMode(said); got != want {
			t.Errorf("%q: %s", said, got)
		}
	}
}

func TestHealthURL(t *testing.T) {
	for _, c := range []struct {
		listen, tls, want string
	}{
		{"", "", "http://127.0.0.1:8650/api/session"},
		{":8650", "", "http://127.0.0.1:8650/api/session"},
		{"0.0.0.0:8650", "", "http://127.0.0.1:8650/api/session"},
		{"[::]:8650", "", "http://[::1]:8650/api/session"},
		{"[::]:9000", "1", "https://[::1]:9000/api/session"},
		{"[::1]:8650", "true", "https://[::1]:8650/api/session"},
		{"192.168.1.5:8650", "", "http://192.168.1.5:8650/api/session"},
	} {
		t.Setenv("CEFIRO_GPU_MANAGER_LISTEN", c.listen)
		t.Setenv("CEFIRO_GPU_MANAGER_TLS", c.tls)
		got, err := healthURL(env("CEFIRO_GPU_MANAGER_LISTEN", ":8650"))
		if err != nil || got != c.want {
			t.Errorf("listen=%q tls=%q: got %q (%v), want %q", c.listen, c.tls, got, err, c.want)
		}
	}
}
