package downloads

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/origin"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

// until waits for something that another goroutine does.
func (x *world) until(what string, f func() bool) {
	x.Helper()
	for range 500 {
		if f() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	x.Fatalf("it never happened: %s", what)
}

// start leaves it running, with a download under way that does not end.
func (x *world) start() {
	x.Helper()
	x.lvfs(cab{"intel-arc-bmg-21.1190.cab", "new", "new image"})
	started := x.slow(hash("new") + "-intel-arc-bmg-21.1190.cab")
	x.w.settle = time.Millisecond
	ctx, end := context.WithCancel(context.Background())
	go x.w.Run(ctx)
	x.Cleanup(func() { end(); x.w.Wait(context.Background()) })
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		x.Fatal("it did not start")
	}
	x.requests()
}

// jam makes its folder one where nothing can be saved, also for root.
func (x *world) jam() (undo func()) {
	x.Helper()
	dir := x.o.Dir
	if err := os.Rename(dir, dir+".away"); err != nil {
		x.Fatal(err)
	}
	return func() {
		if err := os.Rename(dir+".away", dir); err != nil {
			x.Fatal(err)
		}
	}
}

// What cannot be saved did not happen, and what was saved before is still there.
func TestCannotSave(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.w.edit(func(m *memory) { m.Dropped = []string{"one"}; m.Tries["a"] = &tries{N: 2} })
	seen := x.w.memory()
	undo := x.jam()
	if x.w.edit(func(m *memory) { m.Dropped = nil; m.Tries["a"].N = 3 }) == nil {
		t.Fatal("it was saved nowhere")
	}
	x.lvfs(cab{"intel-arc-bmg-21.1190.cab", "new", "new image"})
	x.turn()
	if m := x.w.memory(); len(m.Dropped) != 1 || m.Tries["a"].N != 2 || !m.LVFS.Tried.IsZero() || x.requests() != "" {
		t.Errorf("%+v", m)
	}
	undo()
	x.w.edit(func(m *memory) { m.Tries["a"].N = 9 })
	if seen.Tries["a"].N != 2 {
		t.Error("what was read before has changed")
	}
	x.restart()
	if m := x.w.memory(); len(m.Dropped) != 1 || m.Tries["a"].N != 9 {
		t.Errorf("after a restart: %+v", m)
	}
}

// Whoever asks to look learns that it could not be done, and the page stops waiting.
func TestLookWithoutADisk(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.lvfs(cab{"intel-arc-bmg-21.1190.cab", "new", "new image"})
	x.w.Look()
	x.turn()
	good := x.w.memory().LVFS
	undo := x.jam()
	told := 0
	x.w.o.Changed = func() { told++ }
	if err := x.w.Look(); err != nil {
		t.Fatal(err)
	}
	before := told
	x.turn()
	if s := x.w.State(context.Background()); s.Looking || told == before || s.Looks[0].Status != failed || !strings.Contains(s.Looks[0].Error.EN, "cannot save") || !s.Looks[0].Tried.After(good.Tried) || !s.Looks[0].Good.Equal(good.Good) {
		t.Errorf("%d %+v", told-before, s)
	}
	undo()
	x.w.Look()
	x.turn()
	if s := x.w.State(context.Background()); s.Looks[0].Status != fine {
		t.Errorf("%+v", s.Looks)
	}
}

// The disk fails just when a driver has arrived: nothing breaks.
func TestCannotSaveAtTheEnd(t *testing.T) {
	t.Parallel()
	const content = "MZ this is a driver"
	x := open(t, vm(101, "1"))
	x.offer(content)
	x.files["gfx_win_101.1.exe"] = func(w http.ResponseWriter, r *http.Request) {
		// A folder in the place of the file: it cannot be replaced.
		os.Remove(x.w.path())
		os.MkdirAll(x.w.path()+"/x", 0o700)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(content))
	}
	x.turn()
	if m := x.w.memory(); m.Tries["windows-1"] == nil || !x.w.State(context.Background()).Drivers[0].Have {
		t.Errorf("%+v", m)
	}
	if !slices.ContainsFunc(x.e.Jobs(), func(j *plan.Job) bool { return j.Kind == DriverFetch && j.Status == plan.Failed }) {
		t.Error("the job does not say that something went wrong")
	}
}

// Asking to look now is served while it downloads something, and does not stop it.
func TestLookWhileDownloading(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.start()
	x.w.edit(func(m *memory) { m.LVFS.Tried = time.Now().Add(-time.Hour) })
	if err := x.w.Look(); err != nil {
		t.Fatal(err)
	}
	x.until("look", func() bool { return strings.HasPrefix(x.requests(), "firmware.xml.zst.jcat") })
	x.until("stop looking", func() bool { return !x.w.State(context.Background()).Looking })
	if !x.e.Busy() || !x.w.Bringing(ours) {
		t.Error("the download was stopped")
	}
}

// Turned off while it looks, it stops, asks nobody else and forgets that it had begun.
func TestOffWhileLooking(t *testing.T) {
	t.Parallel()
	for name, off := range map[string]func(x *world){
		"all":   func(x *world) { x.mode = Off },
		"Intel": func(x *world) { x.intel = false },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := open(t)
			x.mode, x.intel = Notify, true
			x.serve("en", feed("9300", "9400"), "")
			x.w.sign = func(ctx context.Context, _ int64, _ origin.Range) (*origin.Signature, error) {
				x.mu.Lock()
				x.asked = append(x.asked, "sign")
				off(x)
				x.mu.Unlock()
				<-ctx.Done()
				return nil, ctx.Err()
			}
			x.turn()
			if got := x.requests(); strings.Count(got, "sign") != 1 {
				t.Errorf("it went on: %s", got)
			}
			if m := x.w.memory(); m.Intel.Status != "" || !m.Intel.Tried.IsZero() || len(m.Read) > 0 {
				t.Errorf("%+v", m)
			}
			x.turn()
			if got := x.requests(); got != "" {
				t.Errorf("turned off, it asked %s", got)
			}
		})
	}
}

// Stopped while it looks inside a driver, it looks again at the next start.
func TestStoppedInsideADriver(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.mode, x.intel = Notify, true
	x.serve("en", feed("8976", "9400"), "")
	x.w.sign = func(context.Context, int64, origin.Range) (*origin.Signature, error) { return &origin.Signature{}, nil }
	ctx, end := context.WithCancel(context.Background())
	x.w.list = func(ctx context.Context, _ int64, _ origin.Range) ([]origin.Entry, error) {
		end()
		return nil, ctx.Err()
	}
	x.w.lookAll(ctx)
	if m := x.w.memory(); len(m.Read) > 0 || !m.Intel.Tried.IsZero() {
		t.Errorf("%+v", m)
	}
}

// One that cannot be looked into does not hide the ones behind it, nor is it looked into
// every day. And the date that counts is not before the signature.
func TestOddDriver(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.mode, x.intel = Notify, true
	x.serve("en", feed("9300", "9400"), "")
	at := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	x.w.sign = func(context.Context, int64, origin.Range) (*origin.Signature, error) {
		return &origin.Signature{Digest: [32]byte{1}, At: at}, nil
	}
	listed := 0
	x.w.list = func(context.Context, int64, origin.Range) ([]origin.Entry, error) {
		if listed++; listed == 1 {
			return []origin.Entry{{Name: "Graphics/other.dll", Size: 1}}, nil
		}
		return []origin.Entry{{Name: "Graphics/ifwi/bmg/fwcode/y.bin", Size: 10, CRC32: 2}}, nil
	}
	x.turn()
	if m := x.w.memory(); listed != 2 || m.Intel.Status != failed || len(m.Intel.Found) != 1 || len(m.Read) != 2 {
		t.Fatalf("%d, %+v", listed, m)
	}
	late := x.w.o.Firmware.Sources()
	if s := late[len(late)-1]; s.Date != "2026-12-20" {
		t.Errorf("date %s", s.Date)
	}
	x.tomorrow()
	x.turn()
	if m := x.w.memory(); listed != 2 || m.Intel.Status != fine {
		t.Errorf("%d, %+v", listed, m.Intel)
	}
}

// Nothing goes on by itself while a card is being written.
func TestWhileWriting(t *testing.T) {
	t.Parallel()
	x := open(t)
	var writing atomic.Bool
	x.w.flashing = func(string) bool { return writing.Load() }
	x.w.soon = time.Millisecond
	x.start()
	writing.Store(true)
	x.until("stop", func() bool { return !x.e.Busy() })
	x.until("count nothing against it", func() bool { return x.w.memory().Tries[ours] == nil && !x.w.Bringing(ours) })
	x.w.edit(func(m *memory) { m.LVFS.Tried = time.Time{} })
	x.requests()
	if err := x.w.Look(); err != nil {
		t.Error(err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := x.requests(); got != "" || !x.w.State(t.Context()).Looking {
		t.Errorf("it does not wait for its turn: %q", got)
	}
	writing.Store(false)
	x.until("look, now that it can", func() bool { return strings.Contains(x.requests(), "firmware.xml.zst.jcat") })
}

// A clock that has gone back does not keep a failed download waiting.
func TestClockBack(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.lvfs(cab{"intel-arc-bmg-21.1190.cab", "new", "new image"})
	x.mode = Notify
	x.turn()
	x.mode = Auto
	x.w.edit(func(m *memory) { m.Tries[ours] = &tries{N: 1, At: time.Now().Add(500 * time.Hour)} })
	if i := x.item(ours); i == nil || i.Status != "next" {
		t.Errorf("%+v", i)
	}
}

// Whoever asked for the page and left does not leave a wrong answer for the others.
func TestGoneBeforeTheAnswer(t *testing.T) {
	t.Parallel()
	x := open(t)
	ctx, end := context.WithCancel(context.Background())
	end()
	cut := false
	x.h.Handle("apt-cache", func(ctx context.Context, _ host.Cmd) (host.Result, error) {
		cut = cut || ctx.Err() != nil
		return host.Result{}, errors.New("nothing here")
	})
	x.w.State(ctx)
	if cut {
		t.Error("apt was asked in the name of somebody who had left")
	}
}

// A link that is taken back ends what was being downloaded with it; one that expires does not.
func TestTakenBack(t *testing.T) {
	t.Parallel()
	x := open(t, sim.VM{ID: 101, Name: "win-101", Devices: []string{"0000:03:00.1"}})
	content := strings.Repeat("0123456789abcdef", 4<<20/16)
	x.offer(content)
	x.turn()
	x.w.Share("windows-1", true)
	give := func(during func()) int {
		out := &cutting{ResponseRecorder: httptest.NewRecorder(), during: during}
		r := httptest.NewRequest("GET", "/d/x", nil)
		r.SetPathValue("code", x.w.memory().Links["windows-1"].Code)
		x.w.ServeHTTP(out, r)
		return out.Body.Len()
	}
	if n := give(func() { x.w.edit(func(m *memory) { m.Links["windows-1"].Until = time.Now().Add(-time.Second) }) }); n != len(content) {
		t.Errorf("expired half way: %d bytes", n)
	}
	x.w.Share("windows-1", true)
	if n := give(func() { x.w.Share("windows-1", false) }); n >= len(content) {
		t.Errorf("taken back half way: %d bytes", n)
	}
}

type cutting struct {
	*httptest.ResponseRecorder
	during func()
}

func (c *cutting) Write(b []byte) (int, error) {
	if c.during != nil {
		c.during()
		c.during = nil
	}
	return c.ResponseRecorder.Write(b)
}
