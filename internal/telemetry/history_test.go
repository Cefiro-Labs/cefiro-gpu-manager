package telemetry

import (
	"fmt"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/model"
)

func watts(w float64) *model.Sample {
	return &model.Sample{Power: model.Power{Card: &w}, VRAM: model.VRAM{Used: -1}}
}

func filled(l []*float32) (n int) {
	for _, v := range l {
		if v != nil {
			n++
		}
	}
	return n
}

var day0 = time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

func TestHistoryResolutions(t *testing.T) {
	h := newHistory()
	now := day0
	for ; now.Sub(day0) < 8*24*time.Hour; now = now.Add(liveEvery) {
		h.add(now, 2*liveEvery, watts(50+10*float64(now.Unix()/60%2))) // 50 and 60 in turns
	}
	for _, c := range []struct {
		d, step time.Duration
		points  int
	}{
		{15 * time.Minute, liveEvery, 600},
		{time.Minute, liveEvery, 40},
		{time.Hour, 15 * time.Second, 240},
		{6 * time.Hour, 45 * time.Second, 480},
		{24 * time.Hour, 4 * time.Minute, 360},
		{7 * 24 * time.Hour, 18 * time.Minute, 560},
		{365 * 24 * time.Hour, 18 * time.Minute, 560},
		{0, liveEvery, 1},
	} {
		q := h.query(now, c.d)
		l := q.Series["power.card"]
		if len(l) != c.points || q.Step != c.step.Milliseconds() || filled(l) < c.points-1 {
			t.Errorf("%s: %d points (%d filled) every %d ms", c.d, len(l), filled(l), q.Step)
		}
		if end := q.From + int64(len(l))*q.Step; end <= now.UnixMilli() || end > now.UnixMilli()+q.Step {
			t.Errorf("%s: ends at %d, now is %d", c.d, end, now.UnixMilli())
		}
		if c.step >= 2*time.Minute {
			if v := *l[len(l)/2]; v < 54 || v > 56 {
				t.Errorf("%s: average %v", c.d, v)
			}
		}
	}
}

func TestHistoryGapsAndHolds(t *testing.T) {
	h := newHistory()
	at := func(s float64) time.Time { return day0.Add(time.Duration(s * float64(time.Second))) }
	series := func(now time.Time, d time.Duration) (string, []*float32) {
		l := h.query(now, d).Series["power.card"]
		out := ""
		for _, v := range l {
			if v == nil {
				out += "."
			} else {
				out += fmt.Sprint(int(*v))
			}
		}
		return out, l
	}
	h.add(at(0), 3*time.Second, watts(1))
	h.add(at(1.5), 3*time.Second, watts(2))
	h.add(at(9), 3*time.Second, watts(3)) // too long without readings: a gap
	if got, _ := series(at(9), 10500*time.Millisecond); got != "1222..3" {
		t.Errorf("%s", got)
	}
	h.add(at(10.5), 2*time.Minute, watts(4)) // at rest: it stands until the next one
	if got, _ := series(at(16.5), 7500*time.Millisecond); got != "44444" {
		t.Errorf("%s", got)
	}
	h.stop(at(13.5)) // asleep
	if got, _ := series(at(16.5), 7500*time.Millisecond); got != "444.." {
		t.Errorf("%s", got)
	}
	h.add(at(18), 3*time.Second, watts(5))
	if got, _ := series(at(18), 7500*time.Millisecond); got != "44..5" {
		t.Errorf("%s", got)
	}
	h.add(at(13.5), 3*time.Second, watts(9)) // the clock was set back
	if got, _ := series(at(13.5), 7500*time.Millisecond); got != ".3449" {
		t.Errorf("%s", got)
	}
	if got, _ := series(at(18), 7500*time.Millisecond); got != "4999." {
		t.Errorf("%s", got)
	}
	if h.query(at(18+3600), time.Minute).Series["power.card"] != nil {
		t.Error("a series without values")
	}
}

// A machine may start with its clock ahead, and get the right time later.
func TestClockSetBack(t *testing.T) {
	periods := []time.Duration{5 * time.Minute, time.Hour, 24 * time.Hour, 7 * 24 * time.Hour}
	for _, by := range []time.Duration{liveEvery, 5 * time.Minute, time.Hour, 24 * time.Hour, 30 * 24 * time.Hour} {
		h := newHistory()
		for s := range 20 {
			h.add(day0.Add(by+time.Duration(s)*liveEvery), 3*liveEvery, watts(10))
		}
		h.add(day0, 3*liveEvery, watts(20))
		h.add(day0.Add(liveEvery), 3*liveEvery, watts(30))
		for _, d := range periods {
			q := h.query(day0.Add(liveEvery), d)
			if l, now := q.Series["power.card"], q.Now["power.card"]; filled(l) == 0 || now == nil || *now != 30 {
				t.Errorf("back by %s, last %s: %d points", by, d, filled(l))
			}
			// What was read with the wrong time does not turn up when that time comes.
			for _, v := range h.query(day0.Add(by+10*liveEvery), d).Series["power.card"] {
				if by > time.Hour && v != nil && *v < 20 {
					t.Fatalf("back by %s, last %s: %v is still there", by, d, *v)
				}
			}
		}
	}

	h := newHistory()
	for now := day0; now.Sub(day0) < 2*time.Hour; now = now.Add(liveEvery) {
		h.add(now, 3*liveEvery, watts(10))
	}
	at := day0.Add(100 * time.Minute)
	h.add(at, 3*liveEvery, watts(10))
	for _, d := range periods {
		q := h.query(at, d)
		if n, want := filled(q.Series["power.card"]), int(min(d, 100*time.Minute).Milliseconds()/q.Step); n < want-1 && d > 15*time.Minute {
			t.Errorf("last %s: %d points of %d: what came before is lost", d, n, want)
		}
	}
}

func TestHistoryIsBounded(t *testing.T) {
	h := newHistory()
	s := watts(1)
	for i := range 500 {
		s.Temps = append(s.Temps, model.Temp{Key: fmt.Sprint(i), C: 1})
	}
	h.add(day0, time.Minute, s)
	for _, r := range h.rings {
		if len(r.series) != maxSeries {
			t.Errorf("%d series", len(r.series))
		}
	}
}

func TestHistoryDropsVanishedSeries(t *testing.T) {
	h := newHistory()
	with := watts(1)
	with.Funcs = []model.Function{{N: 1, Engines: []model.Engine{{Class: "render", Pct: 40}, {Class: "copy", Pct: 60}}}}
	h.add(day0, time.Hour, with)
	h.add(day0.Add(2*liveEvery), time.Hour, watts(1))
	h.add(day0.Add(4*liveEvery), time.Hour, watts(1))
	l := h.query(day0.Add(4*liveEvery), 5*liveEvery).Series["vf.1"]
	if len(l) != 5 || l[0] == nil || *l[0] != 60 || filled(l) != 2 {
		t.Errorf("%v: the VF was held after it was gone", filled(l))
	}
}

// What is read now does not depend on the period on screen, and is not there when the
// card cannot be read.
func TestHistoryNow(t *testing.T) {
	h := newHistory()
	now := day0
	for ; now.Sub(day0) < 2*time.Hour; now = now.Add(liveEvery) {
		h.add(now, 3*liveEvery, watts(20))
	}
	read := func(now time.Time, want float64) {
		t.Helper()
		for _, d := range []time.Duration{5 * time.Minute, time.Hour, 24 * time.Hour, 7 * 24 * time.Hour} {
			q := h.query(now, d)
			v, ok := q.Now["power.card"]
			if q.Series["power.card"] == nil || !ok || len(q.Now) != len(q.Series) {
				t.Fatalf("%s: %v", d, q.Now)
			}
			if want < 0 && v != nil || want >= 0 && (v == nil || *v != float32(want)) {
				t.Errorf("%s at %s: %v, want %v", d, now.Sub(day0), v, want)
			}
		}
	}
	h.add(now, 3*liveEvery, watts(70)) // a peak that the averages dilute
	read(now, 70)
	read(now.Add(2*liveEvery), 70)
	read(now.Add(3*liveEvery), -1) // no reading came
	h.add(now.Add(4*liveEvery), 2*time.Minute, watts(9))
	read(now.Add(4*liveEvery+time.Minute), 9) // at rest: once a minute is how it is measured
	h.stop(now.Add(4*liveEvery + time.Minute))
	read(now.Add(4*liveEvery+time.Minute), -1)
	h.add(now.Add(4*liveEvery+2*time.Minute), 3*liveEvery, &model.Sample{VRAM: model.VRAM{Used: 5}})
	read(now.Add(4*liveEvery+2*time.Minute), -1) // it is measured, but no longer says this
}
