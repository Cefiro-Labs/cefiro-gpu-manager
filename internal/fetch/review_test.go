package fetch

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// Range: a 403 AccessDenied (file gone on Intel's storage) should be ErrGone, as in Save/Get.
func TestReviewRangeGone(t *testing.T) {
	c, n := client(t, func(_ int32, w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		w.Write([]byte("<Error><Code>AccessDenied</Code></Error>"))
	})
	get := c.Range("https://files.example/x", here, time.Millisecond)
	_, err := get(context.Background(), 0, 10)
	if !errors.Is(err, ErrGone) || n.Load() != 1 {
		t.Fatalf("Range returned %v after %d requests", err, n.Load())
	}
}
