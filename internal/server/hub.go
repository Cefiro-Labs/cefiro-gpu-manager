package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/plan"
)

// hub sends events to the open browsers.
type hub struct {
	mu      sync.Mutex
	clients map[chan []byte]bool
	done    chan struct{}
	dirty   map[*plan.Engine]bool
	ended   []*plan.Job
	seenEnd map[*plan.Engine]map[string]struct{}
	timer   *time.Timer
	// after runs once when a job ends.
	after func()
}

func newHub() *hub {
	return &hub{
		clients: map[chan []byte]bool{},
		done:    make(chan struct{}),
		dirty:   map[*plan.Engine]bool{},
		seenEnd: map[*plan.Engine]map[string]struct{}{},
	}
}

func (h *hub) close() { close(h.done) }

func (h *hub) viewers() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.clients) }

func (h *hub) send(event string, v any) {
	b := []byte("{}")
	if v != nil {
		b, _ = json.Marshal(v)
	}
	msg := fmt.Appendf(nil, "event: %s\ndata: %s\n\n", event, b)
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c <- msg:
		default: // a browser that cannot keep up reconnects and reads it all again
			delete(h.clients, c)
			close(c)
		}
	}
}

// jobChanged is called for every line of a job's log: the browsers get the job
// at most five times a second. Terminal job states are captured immediately so
// state invalidation is synchronous and completions are never dropped if a new
// job starts before the next flush.
func (h *hub) jobChanged(e *plan.Engine) {
	jobs := e.Jobs()
	var finished []*plan.Job
	for _, summary := range jobs {
		if summary.Finished == nil {
			continue
		}
		h.mu.Lock()
		_, already := h.seenEnd[e][summary.ID]
		h.mu.Unlock()
		if already {
			break // Jobs() is newest first; older finished jobs were already captured
		}
		if full := e.Job(summary.ID); full != nil && full.Finished != nil {
			finished = append(finished, full)
		}
	}
	slices.Reverse(finished)

	h.mu.Lock()
	after := h.after
	seen := h.seenEnd[e]
	if seen == nil {
		seen = map[string]struct{}{}
		h.seenEnd[e] = seen
	}
	newlyEnded := false
	for _, j := range finished {
		if _, already := seen[j.ID]; already {
			continue
		}
		seen[j.ID] = struct{}{}
		h.ended = append(h.ended, j)
		newlyEnded = true
	}
	if len(seen) > 100 {
		keep := make(map[string]struct{}, len(jobs))
		for _, j := range jobs {
			if _, ok := seen[j.ID]; ok {
				keep[j.ID] = struct{}{}
			}
		}
		h.seenEnd[e] = keep
	}
	h.dirty[e] = true
	if h.timer == nil {
		h.timer = time.AfterFunc(200*time.Millisecond, h.flush)
	}
	h.mu.Unlock()

	if newlyEnded && after != nil {
		after()
	}
}

func (h *hub) flush() {
	h.mu.Lock()
	engines := h.dirty
	ended := h.ended
	h.dirty, h.ended, h.timer = map[*plan.Engine]bool{}, nil, nil
	h.mu.Unlock()

	sent := make(map[string]bool, len(ended))
	for _, j := range ended {
		h.send("job", j)
		sent[j.ID] = true
	}
	for e := range engines {
		jobs := e.Jobs()
		if len(jobs) == 0 || sent[jobs[0].ID] {
			continue
		}
		if j := e.Job(jobs[0].ID); j != nil {
			h.send("job", j)
		}
	}
}

func (s *Server) getEvents(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	c := make(chan []byte, 64)
	h := s.hub
	h.mu.Lock()
	h.clients[c] = true
	h.mu.Unlock()
	samples, leave := s.tele.Subscribe()
	defer func() {
		leave()
		h.mu.Lock()
		delete(h.clients, c)
		h.mu.Unlock()
	}()
	write := func(b []byte) bool {
		rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, err := w.Write(b)
		return err == nil && rc.Flush() == nil
	}
	if !write([]byte(": hello\n\n")) {
		return
	}
	beat := time.NewTicker(20 * time.Second)
	defer beat.Stop()
	for {
		var b []byte
		select {
		case <-r.Context().Done():
			return
		case <-h.done:
			return
		case m, ok := <-c:
			if !ok {
				return
			}
			b = m
		case m, ok := <-samples:
			if !ok {
				return
			}
			j, _ := json.Marshal(m)
			b = fmt.Appendf(nil, "event: sample\ndata: %s\n\n", j)
		case <-beat.C:
			if !s.opt.Open && !s.auth.valid(r) {
				return // logged out, or the session expired
			}
			b = []byte(": beat\n\n")
		}
		if !write(b) {
			return
		}
	}
}
