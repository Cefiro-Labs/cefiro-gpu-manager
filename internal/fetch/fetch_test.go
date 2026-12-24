package fetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/fetch/fetchtest"
	"cefiro-gpu-manager/internal/i18n"
)

type silent struct{}

func (silent) Log(string, ...any)  {}
func (silent) Warn(string, ...any) {}
func (silent) Progress(float64)    {}

func here(h string) bool { return h == "files.example" }

func client(t *testing.T, h func(n int32, w http.ResponseWriter, r *http.Request)) (*Client, *atomic.Int32) {
	n := &atomic.Int32{}
	c := New("1.2", fetchtest.Transport(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.UserAgent(), "cefiro-gpu-manager/1.2 (Linux ") {
			t.Errorf("User-Agent %q", r.UserAgent())
		}
		h(n.Add(1), w, r)
	}))
	c.Pause = time.Millisecond
	return c, n
}

func TestSave(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("firmware "), 9000)
	short, long := sha256.Sum256(data), sha512.Sum512(data)
	sum := hex.EncodeToString(short[:])
	serve := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}
	cut := func(w http.ResponseWriter) { // promises everything, sends half and hangs up
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data[:len(data)/2])
		panic(http.ErrAbortHandler)
	}
	code := func(c int, body string) func(int32, http.ResponseWriter, *http.Request) {
		return func(_ int32, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(c); w.Write([]byte(body)) }
	}
	whole := func(_ int32, w http.ResponseWriter, r *http.Request) { serve(w, r) }
	for _, c := range []struct {
		name   string
		handle func(n int32, w http.ResponseWriter, r *http.Request)
		file   File
		asks   int32
		is     error
		says   string // in the error
	}{
		{"straight", whole, File{Sum: sum, Exact: true}, 1, nil, ""},
		{"with a longer sum", whole, File{Sum: hex.EncodeToString(long[:])}, 1, nil, ""},
		{"resumes", func(n int32, w http.ResponseWriter, r *http.Request) {
			if n == 1 {
				cut(w)
			}
			if r.Header.Get("Range") == "" || r.Header.Get("If-Range") != `"v1"` {
				t.Errorf("it did not resume: %v", r.Header)
			}
			serve(w, r)
		}, File{Sum: sum}, 2, nil, ""},
		{"starts again when the server does not resume", func(n int32, w http.ResponseWriter, r *http.Request) {
			if n == 1 {
				cut(w)
			}
			w.Write(data)
		}, File{Sum: sum}, 2, nil, ""},
		{"server trouble", func(n int32, w http.ResponseWriter, r *http.Request) {
			if n < 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			serve(w, r)
		}, File{Sum: sum}, 3, nil, ""},
		{"always down", code(502, ""), File{Sum: sum}, retries, nil, "ha fallado: 502"},
		{"blocked", code(403, "<html>Request blocked"), File{Sum: sum}, 1, ErrRefused, "bloquean"},
		{"too many", code(429, ""), File{Sum: sum}, 1, ErrRefused, "bloquean"},
		{"withdrawn", code(403, "<Error><Code>AccessDenied</Code></Error>"), File{Sum: sum}, 1, ErrGone, "ya no lo ofrece"},
		{"never there", code(404, ""), File{Sum: sum}, 1, ErrGone, "ya no lo ofrece"},
		{"another file", whole, File{Sum: strings.Repeat("0", 64)}, 1, nil, "no es el que se publicó"},
		{"larger than it said", whole, File{Sum: sum, Bytes: 1000}, 1, nil, "more than expected"},
		{"shorter", whole, File{Sum: sum, Bytes: int64(len(data)) + 1, Exact: true}, 1, nil, "el paquete tiene"},
		{"to plain http", func(_ int32, w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://files.example/x", http.StatusFound)
		}, File{Sum: sum}, 1, nil, "without encryption"},
		{"to another server", func(_ int32, w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example/x", http.StatusFound)
		}, File{Sum: sum}, 1, nil, "elsewhere.example"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl, n := client(t, c.handle)
			x := c.file
			x.URL, x.From = "https://files.example/x.cab", here
			if x.Bytes == 0 {
				x.Bytes = int64(len(data))
			}
			to := filepath.Join(t.TempDir(), "x")
			err := cl.Save(context.Background(), x, to, silent{})
			if (err == nil) != (c.says == "") || err != nil && !strings.Contains(i18n.FromError(err).ES, c.says) || n.Load() != c.asks {
				t.Errorf("after %d requests: %v", n.Load(), err)
			}
			if c.is != nil && !errors.Is(err, c.is) {
				t.Errorf("%v is not %v", err, c.is)
			}
			if got, _ := os.ReadFile(to); err == nil && !bytes.Equal(got, data) {
				t.Error("another content")
			}
		})
	}
}

func TestGet(t *testing.T) {
	t.Parallel()
	c, _ := client(t, func(_ int32, w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"a"` && r.Header.Get("If-Modified-Since") == "yesterday" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"a"`)
		w.Header().Set("Last-Modified", "yesterday")
		w.Write([]byte("hello"))
	})
	ctx := context.Background()
	b, seen, err := c.Get(ctx, "https://files.example/", here, 5, Seen{})
	if string(b) != "hello" || err != nil {
		t.Fatal(string(b), err)
	}
	if _, again, err := c.Get(ctx, "https://files.example/", here, 5, seen); !errors.Is(err, ErrSame) || again != seen {
		t.Error(again, err)
	}
	if _, _, err := c.Get(ctx, "https://files.example/", here, 4, Seen{}); err == nil {
		t.Error("took more than the limit")
	}
	if _, _, err := c.Get(ctx, "http://files.example/", here, 5, Seen{}); err == nil {
		t.Error("asked without encryption")
	}
	if _, _, err := c.Get(ctx, "https://a@other.example/", here, 5, Seen{}); err == nil {
		t.Error("asked another server")
	}
}

func TestRange(t *testing.T) {
	t.Parallel()
	mode := ""
	c, _ := client(t, func(_ int32, w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "whole":
			w.Write([]byte("0123456789"))
		case "other":
			w.Header().Set("Content-Range", "bytes 0-2/10")
			w.WriteHeader(http.StatusPartialContent)
			w.Write([]byte("012"))
		default:
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader("0123456789"))
		}
	})
	get := c.Range("https://files.example/x", here, time.Millisecond)
	ctx := context.Background()
	for i := range 2 {
		if b, err := get(ctx, 3, 3); string(b) != "345" || err != nil {
			t.Error(i, string(b), err)
		}
	}
	if b, err := get(ctx, 8, 5); err == nil {
		t.Errorf("past the end: %q", b)
	}
	for _, mode = range []string{"whole", "other"} {
		if b, err := get(ctx, 3, 3); err == nil {
			t.Errorf("%s: %q", mode, b)
		}
	}
}
