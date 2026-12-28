// Command cefiro-gpu-manager manages Intel Arc Pro B-series cards on Linux from a web UI.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/downloads"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/server"
	"cefiro-gpu-manager/web"
)

// version is set at build time.
var version = "dev"

const usage = `Cefiro GPU Manager: Intel Arc Pro B50/B60/B65/B65 Super/B70 on Linux

  cefiro-gpu-manager serve      web UI (default)
  cefiro-gpu-manager provision  apply the saved configuration to the cards (boot service)
  cefiro-gpu-manager health     check that the web UI answers
  cefiro-gpu-manager version

Run "cefiro-gpu-manager <command> -h" for its options. Every option also has an
environment variable:

  CEFIRO_GPU_MANAGER_LISTEN     CEFIRO_GPU_MANAGER_DATA
  CEFIRO_GPU_MANAGER_PASSWORD   CEFIRO_GPU_MANAGER_READONLY
  CEFIRO_GPU_MANAGER_TLS        CEFIRO_GPU_MANAGER_DEMO
  CEFIRO_GPU_MANAGER_HOST_DATA  CEFIRO_GPU_MANAGER_DOWNLOADS
`

func main() {
	log.SetFlags(0)
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	var err error
	switch cmd {
	case "serve":
		err = serve(ctx, args)
	case "provision":
		err = provision(ctx, args)
	case "health":
		err = health(args)
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		log.Fatalf("cefiro-gpu-manager: %v", err)
	}
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// envOn reads a yes or a no; known is false when it is neither. Compose passes an
// empty value for what is not set, and Docker keeps quotes and comments in it.
func envOn(name string) (on, known bool) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true, true
	case "", "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

// switches reads the variables that turn something on. One that is not understood
// must not pass for a no: whoever wrote it wanted the safe side.
func switches() (readOnly, demo, useTLS bool, err error) {
	readOnly, known := envOn("CEFIRO_GPU_MANAGER_READONLY")
	if !known {
		readOnly = true
		log.Printf("CEFIRO_GPU_MANAGER_READONLY=%[1]s is neither 1 nor 0: read-only, to be safe / CEFIRO_GPU_MANAGER_READONLY=%[1]s no es 1 ni 0: solo mirar, por seguridad", os.Getenv("CEFIRO_GPU_MANAGER_READONLY"))
	}
	for name, on := range map[string]*bool{"CEFIRO_GPU_MANAGER_DEMO": &demo, "CEFIRO_GPU_MANAGER_TLS": &useTLS} {
		if name == "CEFIRO_GPU_MANAGER_DEMO" && demoOf() != "" {
			demo = true
			continue
		}
		if *on, known = envOn(name); !known {
			err = fmt.Errorf("%[1]s=%[2]s is neither 1 nor 0: correct it / %[1]s=%[2]s no es 1 ni 0: corrígelo", name, os.Getenv(name))
		}
	}
	return readOnly, demo, useTLS, err
}

// downloadsMode reads what to do about downloads until somebody chooses in the web page.
// Whoever wrote something that is not understood wanted something other than the usual.
func downloadsMode(said string) string {
	switch s := strings.ToLower(strings.TrimSpace(said)); s {
	case "", "1", "true", "yes", "on":
		return downloads.Auto
	case "0", "false", "no":
		return downloads.Off
	default:
		if !slices.Contains(downloads.Modes, s) {
			log.Printf("CEFIRO_GPU_MANAGER_DOWNLOADS=%[1]s is not auto, notify or off: off, to be safe / CEFIRO_GPU_MANAGER_DOWNLOADS=%[1]s no es auto, notify ni off: apagadas, por seguridad", said)
			return downloads.Off
		}
		return s
	}
}

func serve(ctx context.Context, args []string) error {
	data := "/var/lib/cefiro-gpu-manager"
	if _, err := os.Stat("/.dockerenv"); err == nil {
		data = "/data"
	}
	lookOnly, simulated, secure, err := switches()
	if err != nil {
		return err
	}
	f := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := f.String("listen", env("CEFIRO_GPU_MANAGER_LISTEN", ":8650"), "address and port")
	dir := f.String("data", env("CEFIRO_GPU_MANAGER_DATA", data), "directory for the configuration and the firmware library")
	readOnly := f.Bool("read-only", lookOnly, "look, but never change anything on the host")
	demo := f.Bool("demo", simulated, "use a simulated machine")
	useTLS := f.Bool("tls", secure, "HTTPS with tls.crt and tls.key from the data directory (created if missing)")
	bring := f.String("downloads", os.Getenv("CEFIRO_GPU_MANAGER_DOWNLOADS"), "what to do about new firmware and drivers until it is chosen in the web UI: auto (download them), notify or off")
	f.Parse(args)

	if p, err := filepath.Abs(*dir); err == nil && p == "/etc/cefiro-gpu-manager" {
		return errors.New("--data cannot be /etc/cefiro-gpu-manager: the boot service keeps its own files there")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	o := server.Options{
		AllowedHosts: os.Getenv("CEFIRO_GPU_MANAGER_HOSTS"), Listen: *listen, DataDir: *dir, Password: os.Getenv("CEFIRO_GPU_MANAGER_PASSWORD"), ReadOnly: *readOnly, TLS: *useTLS, Downloads: downloadsMode(*bring),
		Version: version, UI: web.Files(), Self: boot.Self{Binary: self, DataDir: os.Getenv("CEFIRO_GPU_MANAGER_HOST_DATA")},
	}
	os.Unsetenv("CEFIRO_GPU_MANAGER_PASSWORD") // not for the commands we run
	if *demo {
		if err := setupDemo(&o); err != nil {
			return err
		}
	} else {
		o.Host = host.NewReal("")
	}
	s, err := server.New(o)
	if err != nil {
		return err
	}
	return s.Run(ctx)
}

func provision(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("provision", flag.ExitOnError)
	file := f.String("config", "/etc/cefiro-gpu-manager/config.json", "saved configuration")
	f.Parse(args)
	c, err := config.Load(*file)
	if err != nil {
		return err
	}
	return boot.Provision(ctx, host.NewReal(""), c, func(l string) { log.Print(l) })
}

// health asks the server for its public endpoint. The certificate is ours and
// self-signed, and the address is this same machine.
func health(args []string) error {
	f := flag.NewFlagSet("health", flag.ContinueOnError)
	addr := f.String("listen", env("CEFIRO_GPU_MANAGER_LISTEN", ":8650"), "address and port")
	if err := f.Parse(args); err != nil {
		return err
	}
	u, err := healthURL(*addr)
	if err != nil {
		return err
	}
	c := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	r, err := c.Get(u)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return errors.New(r.Status)
	}
	return nil
}

func healthURL(listen string) (string, error) {
	addr, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", err
	}
	if addr == "" {
		addr = "127.0.0.1"
	} else if ip := net.ParseIP(addr); ip != nil && ip.IsUnspecified() {
		if ip.To4() == nil {
			addr = "::1"
		} else {
			addr = "127.0.0.1"
		}
	}
	scheme := "http"
	if on, _ := envOn("CEFIRO_GPU_MANAGER_TLS"); on {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(addr, port) + "/api/session", nil
}
