// Package fetch asks for things to the servers of those who publish firmware and
// drivers: only over HTTPS, only where each thing is known to be, and never for more
// than it should be.
package fetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cefiro-gpu-manager/internal/i18n"
)

const (
	// Reserve is the disk space never used.
	Reserve = 256 << 20

	stall   = time.Minute // without a byte
	retries = 5
)

// Errors that trying again soon will not solve.
var (
	// ErrSame: what is there is what was seen the last time.
	ErrSame = errors.New("not modified")
	// ErrGone: the server no longer has it.
	ErrGone = i18n.Err("el servidor ya no lo ofrece", "the server no longer offers it")
	// ErrRefused: the server does not want to answer now.
	ErrRefused = i18n.Err("el servidor ha rechazado la petición. Intel y LVFS bloquean un rato a quien pide mucho seguido; prueba más tarde",
		"the server rejected the request. Intel and LVFS block for a while whoever asks for a lot in a row; try later")
	// ErrUnreachable: nobody answered, or the server is out of order.
	ErrUnreachable = i18n.Err("no se ha podido conectar con el servidor", "could not connect to the server")
	// ErrDisk: no room left.
	ErrDisk = i18n.Err(
		"No queda sitio en el disco de datos de Cefiro. Libera espacio y vuelve a probar.",
		"Cefiro's data disk is full. Free some space and try again.")
)

// Client makes the requests, one connection each: Intel's servers block for some
// minutes whoever asks for much at once.
type Client struct {
	// Pause between two tries.
	Pause time.Duration

	transport http.RoundTripper
	agent     string
}

// New builds a client that says it is this version of Cefiro, as LVFS asks. t is for the
// tests.
func New(version string, t http.RoundTripper) *Client {
	if t == nil {
		t = &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: 20 * time.Second}).DialContext,
			TLSHandshakeTimeout: 20 * time.Second, ResponseHeaderTimeout: stall, ForceAttemptHTTP2: true, IdleConnTimeout: time.Minute,
		}
	}
	return &Client{Pause: 3 * time.Second, transport: t, agent: "cefiro-gpu-manager/" + version + " (Linux " + runtime.GOARCH + ")"}
}

// permanent marks an error that trying again will not solve.
type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }

// told is an error for whoever is not going to try again at once.
func told(err error) error {
	var p permanent
	if err == nil || errors.As(err, &p) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnreachable, err)
}

// Hosts tells whether a server is one of those that may have something.
type Hosts func(string) bool

func (c *Client) do(ctx context.Context, address string, from Hosts, head map[string]string) (*http.Response, error) {
	allowed := func(u *url.URL) error {
		switch {
		case u.Scheme != "https":
			return permanent{errors.New("the address is without encryption")}
		case !from(u.Hostname()) || u.User != nil:
			return permanent{fmt.Errorf("%s is not one of the servers this comes from", u.Hostname())}
		}
		return nil
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, permanent{errors.New("invalid address")}
	}
	if err := allowed(r.URL); err != nil {
		return nil, err
	}
	r.Header.Set("User-Agent", c.agent)
	r.Header.Set("Accept-Encoding", "identity")
	for k, v := range head {
		r.Header.Set(k, v)
	}
	h := http.Client{Transport: c.transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return permanent{errors.New("too many redirections")}
		}
		return allowed(r.URL)
	}}
	return h.Do(r)
}

// refusal says why an answer is not the one expected.
func refusal(res *http.Response) error {
	switch code := res.StatusCode; {
	case code == http.StatusNotFound, code == http.StatusGone:
		return permanent{ErrGone}
	case code == http.StatusForbidden:
		// Intel's storage says this of a file that was taken down, and of one that never was.
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
		if bytes.Contains(b, []byte("<Code>AccessDenied</Code>")) {
			return permanent{ErrGone}
		}
		return permanent{ErrRefused}
	case code == http.StatusTooManyRequests, code == http.StatusPreconditionFailed, code == http.StatusUnavailableForLegalReasons:
		return permanent{ErrRefused}
	case code >= 500:
		return errors.New(res.Status)
	}
	return permanent{errors.New("unexpected answer: " + res.Status)}
}

// Seen is what a server said of a page, to ask later whether it is still the same.
type Seen struct {
	ETag     string `json:"etag,omitempty"`
	Modified string `json:"modified,omitempty"`
}

// Get reads something small, up to max bytes. It returns ErrSame when it has not changed
// since old.
func (c *Client) Get(ctx context.Context, address string, from Hosts, max int64, old Seen) ([]byte, Seen, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	head := map[string]string{}
	if old.ETag != "" {
		head["If-None-Match"] = old.ETag
	}
	if old.Modified != "" {
		head["If-Modified-Since"] = old.Modified
	}
	res, err := c.do(ctx, address, from, head)
	if err != nil {
		return nil, Seen{}, told(err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotModified && old != (Seen{}):
		return nil, old, ErrSame
	case res.StatusCode != http.StatusOK:
		return nil, Seen{}, told(refusal(res))
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err != nil {
		return nil, Seen{}, told(err)
	}
	if int64(len(b)) > max {
		return nil, Seen{}, permanent{errors.New("the server sent more than expected")}
	}
	return b, Seen{res.Header.Get("ETag"), res.Header.Get("Last-Modified")}, nil
}

// Range reads parts of a file that is not worth having whole, with a rest between them.
func (c *Client) Range(address string, from Hosts, rest time.Duration) func(ctx context.Context, off, n int64) ([]byte, error) {
	first := true
	return func(ctx context.Context, off, n int64) ([]byte, error) {
		if !first {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(rest):
			}
		}
		first = false
		span := fmt.Sprintf("%d-%d", off, off+n-1)
		var last error
		for try := 1; try <= 3; try++ {
			if try > 1 {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(c.Pause * time.Duration(try-1)):
				}
			}
			rctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			res, err := c.do(rctx, address, from, map[string]string{"Range": "bytes=" + span})
			if err != nil {
				cancel()
				last = told(err)
				var p permanent
				if ctx.Err() != nil || errors.As(last, &p) || errors.Is(last, ErrRefused) {
					return nil, last
				}
				continue
			}
			if res.StatusCode != http.StatusPartialContent {
				last = told(refusal(res))
				res.Body.Close()
				cancel()
				if res.StatusCode == http.StatusOK { // it would send it whole
					return nil, permanent{errors.New("the server does not give parts of the file")}
				}
				var p permanent
				if errors.As(last, &p) || errors.Is(last, ErrRefused) {
					return nil, last
				}
				continue
			}
			if !strings.HasPrefix(res.Header.Get("Content-Range"), "bytes "+span+"/") {
				res.Body.Close()
				cancel()
				return nil, permanent{errors.New("the server gave another part of the file")}
			}
			b := make([]byte, n)
			_, err = io.ReadFull(res.Body, b)
			res.Body.Close()
			cancel()
			if err == nil {
				return b, nil
			}
			last = told(err)
			if ctx.Err() != nil {
				return nil, last
			}
		}
		return nil, last
	}
}

// File is something to download whole.
type File struct {
	URL   string
	From  Hosts
	Bytes int64
	Exact bool   // it has exactly Bytes; if not, it may have up to a twentieth more
	Sum   string // SHA-256 or SHA-512, in hexadecimal. "" when nobody has said it
}

// Report is where a download tells how it goes.
type Report interface {
	Log(format string, a ...any)
	Warn(format string, a ...any)
	Progress(float64)
}

// Save downloads a file with a single connection, and goes on from where it was when that
// is cut. What is left when it fails is of no use.
func (c *Client) Save(ctx context.Context, x File, to string, say Report) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	say.Log("GET %s", x.URL)
	f, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	d := saving{c: c, x: x, f: f, say: say}
	const maxAttempts = 25
	for try, total := 1, 1; ; try, total = try+1, total+1 {
		before := d.got
		err := d.request(ctx)
		if err == nil {
			break
		}
		if ctx := ctx.Err(); ctx != nil {
			return ctx
		}
		if d.got > before {
			try = 1 // it advances: only failures in a row count
		}
		var p permanent
		if errors.As(err, &p) || errors.Is(err, ErrDisk) || try >= retries || total >= maxAttempts {
			return i18n.Because("La descarga ha fallado", "The download failed", err)
		}
		say.Warn("interrupted at %d bytes, trying again: %v", d.got, err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.Pause * time.Duration(try)):
		}
	}
	if x.Exact && d.got != x.Bytes {
		return i18n.Err("Se han recibido %[1]d bytes y el paquete tiene %[2]d.", "%[1]d bytes arrived and the package has %[2]d.", d.got, x.Bytes)
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if x.Sum == "" {
		return nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	name, sum := "sha256", hash.Hash(sha256.New())
	if len(x.Sum) == 2*sha512.Size {
		name, sum = "sha512", sha512.New()
	}
	if _, err := io.Copy(sum, f); err != nil {
		return err
	}
	if h := hex.EncodeToString(sum.Sum(nil)); h != x.Sum {
		return i18n.Err("El paquete descargado no es el que se publicó (su huella %[1]s es %[2]s). Se ha descartado.",
			"The downloaded package is not the one that was published (its %[1]s is %[2]s). It was discarded.", name, h)
	}
	say.Log("%s %s: correct", name, x.Sum)
	return nil
}

// saving is a download under way.
type saving struct {
	c   *Client
	x   File
	f   *os.File
	say Report
	got int64
	tag string
}

// request asks once, from where the last one stopped.
func (d *saving) request(ctx context.Context) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	head := map[string]string{}
	if d.got > 0 && d.tag != "" {
		head["Range"] = "bytes=" + strconv.FormatInt(d.got, 10) + "-"
		head["If-Range"] = d.tag
	}
	res, err := d.c.do(ctx, d.x.URL, d.x.From, head)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusPartialContent && d.got > 0 && validRange(res.Header.Get("Content-Range"), d.got, res.ContentLength):
	case res.StatusCode == http.StatusOK:
		d.got = 0 // from the beginning, by choice of the server or because the file changed
	default:
		return refusal(res)
	}
	if d.tag = res.Header.Get("ETag"); strings.HasPrefix(d.tag, "W/") {
		d.tag = "" // a weak one cannot vouch for a range
	}
	if _, err := d.f.Seek(d.got, io.SeekStart); err != nil {
		return err
	}
	if err := d.f.Truncate(d.got); err != nil {
		return err
	}
	total := d.got + res.ContentLength
	if res.ContentLength < 0 {
		total = d.x.Bytes
	}
	limit := d.x.Bytes + d.x.Bytes/20
	if d.x.Exact {
		limit = d.x.Bytes
	}
	if total > limit {
		return permanent{fmt.Errorf("the server offers %d bytes, more than expected", total)}
	}
	watch := time.AfterFunc(stall, func() { cancel(errors.New("the connection stalled")) })
	defer watch.Stop()
	dir := filepath.Dir(d.f.Name())
	buf, shown := make([]byte, 256<<10), 0.0
	for checked := int64(-1); ; {
		if d.got-checked > 32<<20 || checked < 0 {
			if checked = d.got; Free(dir) < Reserve {
				return ErrDisk
			}
		}
		n, err := res.Body.Read(buf)
		watch.Reset(stall)
		if _, werr := d.f.Write(buf[:n]); werr != nil {
			if errors.Is(werr, syscall.ENOSPC) {
				return ErrDisk
			}
			return permanent{werr}
		}
		d.got += int64(n)
		if p := float64(d.got) / float64(max(total, 1)); p-shown >= 0.005 || p >= 1 {
			shown = p
			d.say.Progress(p)
		}
		if d.got > limit {
			return permanent{errors.New("the server sent more than expected")}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if c := context.Cause(ctx); c != nil {
				return c
			}
			return err
		}
	}
}

// validRange reports whether a 206 Content-Range covers from start through the end of the file.
func validRange(header string, start, length int64) bool {
	rest, ok := strings.CutPrefix(header, "bytes ")
	if !ok {
		return false
	}
	span, totalStr, ok := strings.Cut(rest, "/")
	if !ok || totalStr == "*" {
		return false
	}
	fromStr, toStr, ok := strings.Cut(span, "-")
	if !ok {
		return false
	}
	from, err1 := strconv.ParseInt(fromStr, 10, 64)
	to, err2 := strconv.ParseInt(toStr, 10, 64)
	total, err3 := strconv.ParseInt(totalStr, 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || from != start || to < from || to != total-1 {
		return false
	}
	return length < 0 || to-from+1 == length
}

// Free is the disk space left where a folder is.
func Free(dir string) int64 {
	var s syscall.Statfs_t
	if syscall.Statfs(dir, &s) != nil {
		return 0
	}
	return int64(s.Bavail) * int64(s.Bsize)
}
