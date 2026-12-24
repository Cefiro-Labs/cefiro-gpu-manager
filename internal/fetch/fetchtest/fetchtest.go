// Package fetchtest stands in for the servers of the publishers in tests.
package fetchtest

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Transport takes every request, whatever its host, to a handler, over HTTPS.
func Transport(t testing.TB, h http.HandlerFunc) http.RoundTripper {
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}
}
