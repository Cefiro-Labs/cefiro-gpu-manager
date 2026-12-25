package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"cefiro-gpu-manager/internal/model"
)

const (
	a = "0000:03:00.0"
	b = "0000:43:00.0"
)

func b50() *Card { return &Card{Device: "e212", SubVendor: "8086", SubDevice: "1114"} }
func b60() *Card { return &Card{Device: "e211", SubVendor: "1849", SubDevice: "6023"} }

func (c *Card) with(m model.Mode, vfs int, cap int) *Card {
	if c.Mode = m; vfs > 0 {
		c.SRIOV = &model.SRIOVConfig{VFs: make([]model.VFConfig, vfs)}
	}
	if cap > 0 {
		c.Tuning = &model.TuningConfig{PowerCap: &cap}
	}
	return c
}

func (c *Card) booted(w float64) *Card { c.BootPower = w; return c }

func (c *Card) noted() *Card {
	c.Seen, c.FWDataSHA, c.UnlockFWData = &Seen{TotalVFs: 24}, "abc", true
	return c
}

func (c *Card) locked() *Card { c.noted().UnlockFWData = false; return c }

func of(cards map[string]*Card) *Config {
	c := Defaults()
	c.Cards = cards
	return c
}

func gpu(c *Card) *model.GPU {
	return &model.GPU{BDF: a, Device: c.Device, SubVendor: c.SubVendor, SubDevice: c.SubDevice}
}

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// host is a machine with the boot service, or without it when there is no copy.
type host struct {
	copy  string
	mute  error // its copy cannot be read
	full  error // nor written
	wrote int
}

func (h *host) reach() Host {
	return Host{Load: func(bool) (*Config, error) {
		if h.mute != nil || h.copy == "" {
			return nil, h.mute
		}
		return Parse([]byte(h.copy))
	}, Save: func(c *Config) error {
		if h.mute != nil || h.full != nil {
			return errors.Join(h.mute, h.full)
		}
		h.copy = string(c.JSON())
		h.wrote++
		return nil
	}}
}

func linked(t *testing.T, dir string, h *host) *Store {
	t.Helper()
	s := open(t, dir)
	s.Host = h.reach()
	if _, err := s.Follow(); err != nil {
		t.Fatal(err)
	}
	return s
}

func split(n int) func(*Card) {
	return func(c *Card) { c.SRIOV = &model.SRIOVConfig{VFs: make([]model.VFConfig, n)} }
}

// While there is a copy on the host, its decisions are the ones that count, also
// when it has none, except for what it is still owed.
func TestFollow(t *testing.T) {
	type cards = map[string]*Card
	for _, c := range []struct {
		name         string
		mine, theirs cards
		owed         map[string]Decisions
		want         cards
	}{
		{"unknown here", cards{}, cards{a: b50().noted().with("sriov", 2, 9)}, nil, cards{a: b50().locked().with("sriov", 2, 9)}},
		{"only noted here", cards{a: b50().noted()}, cards{a: b50().with("sriov", 2, 9)}, nil, cards{a: b50().noted().with("sriov", 2, 9)}},
		{"older here", cards{a: b50().noted().with("sriov", 4, 5)}, cards{a: b50().with("xe", 0, 0)}, nil, cards{a: b50().noted().with("xe", 0, 0)}},
		{"nothing decided there", cards{a: b50().noted().with("sriov", 4, 5)}, cards{a: b50()}, nil, cards{a: b50().noted()}},
		{"what it booted with", cards{a: b50().noted()}, cards{a: b50().with("xe", 0, 80).booted(90)}, nil, cards{a: b50().noted().with("xe", 0, 80).booted(90)}},
		{"unknown there", cards{a: b50().noted().with("sriov", 4, 5)}, cards{}, nil, cards{a: b50().noted()}},
		{"the same", cards{a: b50().noted().with("sriov", 2, 9)}, cards{a: b50().with("sriov", 2, 9)}, nil, cards{a: b50().noted().with("sriov", 2, 9)}},
		{"another card there", cards{a: b60().noted().with("vfio", 0, 0)}, cards{a: b50().noted().with("sriov", 2, 0)}, nil, cards{a: b50().locked().with("sriov", 2, 0)}},
		{"the mode is owed", cards{a: b50().with("xe", 4, 5)}, cards{a: b50().with("sriov", 2, 9)}, map[string]Decisions{a: {Mode: true}}, cards{a: b50().with("xe", 2, 9)}},
		{"no split and no tuning are owed", cards{a: b50().with("sriov", 0, 0)}, cards{a: b50().with("sriov", 2, 9)}, map[string]Decisions{a: {SRIOV: true, Tuning: true}}, cards{a: b50().with("sriov", 0, 0)}},
		{"owed, and unknown there", cards{a: b50().with("vfio", 4, 0)}, cards{}, map[string]Decisions{a: {Mode: true}}, cards{a: b50().with("vfio", 0, 0)}},
		{"forgotten here", cards{}, cards{a: b50().with("sriov", 2, 0), b: b60()}, map[string]Decisions{a: {Mode: true, SRIOV: true}}, cards{b: b60()}},
		{"replaced here by another card", cards{a: b60().noted()}, cards{a: b50().with("sriov", 2, 0)}, map[string]Decisions{a: {true, true, true}}, cards{a: b60().noted()}},
	} {
		got := of(c.mine)
		if got.follow(of(c.theirs), c.owed); string(got.JSON()) != string(of(c.want).JSON()) {
			t.Errorf("%s:\n%s\nwant\n%s", c.name, got.JSON(), of(c.want).JSON())
		}
	}
}

// What a save does with the copy of the host, step by step.
func TestWhatReachesTheHost(t *testing.T) {
	h := &host{copy: string(of(map[string]*Card{b: b60().with("vfio", 0, 0)}).JSON())}
	dir := t.TempDir()
	s := linked(t, dir, h)
	g := gpu(b50())
	note := func(n int) func() error {
		return func() error { return s.UpdateCard(g, func(c *Card) { c.Seen = &Seen{TotalVFs: n} }) }
	}
	disk := func() string { b, _ := os.ReadFile(filepath.Join(dir, "config.json")); return string(b) }
	const broken = "{\"cards\":"
	for _, step := range []struct {
		name  string
		host  func()
		do    func() error
		wrote bool
		owed  bool
	}{
		{"only following", nil, func() error { _, err := s.Follow(); return err }, false, false},
		{"a note", nil, note(24), true, false},
		{"the same note", nil, note(24), false, false},
		{"a split", nil, func() error { return s.Saver(g)(split(2)) }, true, false},
		{"the same split", nil, func() error { return s.Saver(g)(split(2)) }, false, false},
		{"another split, without room", func() { h.full = errors.New("disk full") }, func() error { return s.Saver(g)(split(3)) }, false, true},
		{"a note, without room", nil, note(7), false, true},
		{"it goes when there is room again", func() { h.full = nil }, func() error { _, err := s.Follow(); return err }, true, false},
		{"a note on a broken copy", func() { h.copy = broken }, note(8), false, false},
		{"a decision on a broken copy", nil, func() error { return s.UpdateCard(g, func(c *Card) { c.Mode = model.ModeSRIOV }) }, true, false},
		{"nobody answers", func() { h.mute = errors.New("busy") }, func() error { return s.UpdateCard(g, func(c *Card) { c.Mode = model.ModeXe }) }, false, true},
		{"it answers again", func() { h.mute = nil }, note(9), true, false},
		{"forgotten, without room", func() { h.full = errors.New("disk full") }, func() error {
			return s.Update(func(c *Config) error { delete(c.Cards, a); return nil })
		}, false, true},
		{"still forgotten", nil, func() error { _, err := s.Follow(); return err }, false, true},
		{"and there too", func() { h.full = nil }, func() error { _, err := s.Follow(); return err }, true, false},
		{"the service is gone", func() { h.copy = "" }, func() error { return s.Saver(g)(split(4)) }, false, false},
	} {
		if step.host != nil {
			step.host()
		}
		was, wrote := h.copy, h.wrote
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if (h.wrote > wrote) != step.wrote || (h.copy != was) != step.wrote {
			t.Errorf("%s: written %d times\n%s", step.name, h.wrote-wrote, h.copy)
		}
		if owed := strings.Contains(disk(), "\"owed\""); owed != step.owed || strings.Contains(h.copy, "owed") {
			t.Errorf("%s: owed %v\n%s", step.name, owed, disk())
		}
		// Both agree, unless something is owed or the copy says nothing.
		if !step.owed && h.copy != "" && h.copy != broken && h.copy != disk() {
			t.Errorf("%s:\n%s\nand on the host\n%s", step.name, disk(), h.copy)
		}
	}
	if k := s.Get().Cards; k[a].SRIOV == nil || len(k[a].SRIOV.VFs) != 4 || k[b].Mode != model.ModeVFIO {
		t.Errorf("%s", s.Get().JSON())
	}
	if err := s.Update(func(c *Config) error { c.Cards = nil; return errors.New("no") }); err == nil || len(s.Get().Cards) != 2 {
		t.Error("a save that failed changed something")
	}
}

// What is owed survives a restart, and is worth more than the copy until it arrives.
func TestOwedAfterARestart(t *testing.T) {
	h := &host{copy: string(of(map[string]*Card{a: b50().with("sriov", 2, 9)}).JSON())}
	dir := t.TempDir()
	s := linked(t, dir, h)
	h.full = errors.New("disk full")
	if err := s.UpdateCard(gpu(b50()), func(c *Card) { c.SRIOV = nil }); err != nil {
		t.Fatal(err)
	}
	if k := linked(t, dir, h).Get().Cards[a]; k.SRIOV != nil || k.Mode != model.ModeSRIOV {
		t.Errorf("%+v", k)
	}
	h.full = nil
	// Meanwhile somebody else has decided about something else.
	h.copy = string(of(map[string]*Card{a: b50().with("sriov", 2, 7)}).JSON())
	k := linked(t, dir, h).Get().Cards[a]
	there, err := Parse([]byte(h.copy))
	if err != nil || k.SRIOV != nil || *k.Tuning.PowerCap != 7 || there.Cards[a].SRIOV != nil || *there.Cards[a].Tuning.PowerCap != 7 {
		t.Errorf("%+v\n%s", k, h.copy)
	}
}

// A new data directory takes everything from the host; one that already has something
// keeps its own settings and notes. The original is never changed by looking.
func TestNewDirectory(t *testing.T) {
	theirs := of(map[string]*Card{a: b50().noted().with("sriov", 2, 9), b: b60().noted()})
	theirs.Settings.AlertTempC = 70
	h := &host{copy: string(theirs.JSON())}
	h.mute = errors.New("still starting")
	dir := t.TempDir()
	s := linked(t, dir, h)
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("nothing to take, and something was written: %v", err)
	}
	h.mute = nil // it was not too late
	taken, err := s.Follow()
	if err != nil || !slices.Equal(taken, []string{a}) {
		t.Errorf("%v %v", taken, err)
	}
	c := open(t, dir).Get()
	if k := c.Cards[a]; k.Mode != model.ModeSRIOV || len(k.SRIOV.VFs) != 2 || *k.Tuning.PowerCap != 9 || k.Seen == nil || k.FWDataSHA != "abc" || c.Cards[b].Seen == nil || c.Settings.AlertTempC != 70 {
		t.Errorf("%s", c.JSON())
	}
	if c.Cards[a].UnlockFWData || c.Cards[b].UnlockFWData {
		t.Error("the lock of FWDATA came open from the other installation")
	}
	if h.wrote != 0 {
		t.Errorf("%s", h.copy)
	}
	if err := s.Update(func(c *Config) error { c.Settings.AlertTempC = 80; return nil }); err != nil {
		t.Fatal(err)
	}
	h.copy = string(theirs.JSON())
	if s := linked(t, dir, h); s.Get().Settings.AlertTempC != 80 || !s.Follows(theirs) {
		t.Errorf("%s", s.Get().JSON())
	}
}

// A data directory that cannot be written changes nothing, here or on the host.
func TestNoRoomHere(t *testing.T) {
	h := &host{copy: string(of(map[string]*Card{a: b50().with("sriov", 2, 9)}).JSON())}
	dir := t.TempDir()
	s := open(t, dir)
	if err := os.Mkdir(filepath.Join(dir, "config.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.Host = h.reach()
	if _, err := s.Follow(); err == nil || len(s.Get().Cards) != 0 || s.Follows(of(map[string]*Card{a: b50().with("sriov", 2, 9)})) {
		t.Errorf("%v %s", err, s.Get().JSON())
	}
	if err := s.UpdateCard(gpu(b50()), split(3)); err == nil || h.wrote != 0 {
		t.Errorf("%v, written %d times", err, h.wrote)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("temp files left behind: %v (%v)", entries, err)
	}
}

func TestAtomicWritePermissionsAndCleanup(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if err := s.UpdateCard(gpu(b50()), split(2)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("config.json perm = %o, want 0600", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "config.json" {
		t.Errorf("unexpected files in %s: %v (%v)", dir, entries, err)
	}
}

func TestSavesAtTheSameTime(t *testing.T) {
	h := &host{copy: string(Defaults().JSON())}
	one, two := linked(t, t.TempDir(), h), linked(t, t.TempDir(), h)
	var wg sync.WaitGroup
	for i := range 20 {
		g := &model.GPU{BDF: fmt.Sprintf("0000:%02x:00.0", i), Device: "e212"}
		wg.Go(func() {
			if err := one.UpdateCard(g, split(i+1)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, err := two.Follow(); err != nil || h.copy != string(one.Get().JSON()) || h.copy != string(two.Get().JSON()) || len(two.Get().Cards) != 20 {
		t.Errorf("%v\n%s", err, h.copy)
	}
}
