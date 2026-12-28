package server

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/sriov"
)

// stateCache keeps the last reading of the machine for a few seconds: one page
// load asks for it several times.
type stateCache struct {
	s *Server

	reading sync.Mutex // held during a reading, which may take long on a hung card
	told    []byte     // the reading that the browsers were last told about

	mu         sync.Mutex
	generation uint64
	last       *model.State
	at         time.Time
	seen       boot.Seen // by the doctor
}

// see notes down what the doctor has found, and tells whether it is news.
func (c *stateCache) see(n boot.Seen) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == n {
		return false
	}
	c.generation++
	c.seen, c.at = n, time.Time{}
	return true
}

const stateLife = 3 * time.Second

func (c *stateCache) known(life time.Duration) (st *model.State, fresh bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last, c.last != nil && time.Since(c.at) < life
}

func (c *stateCache) get() *model.State {
	last, fresh := c.known(stateLife)
	if !fresh {
		c.reading.Lock()
		defer c.reading.Unlock()
		if last, fresh = c.known(stateLife); !fresh { // somebody else may have read it meanwhile
			c.read()
			last, _ = c.known(0)
		}
	}
	st := *last
	st.Busy = c.s.engine.Busy()
	return &st
}

// refresh reads again and reports whether something changed since it last said
// so: the caller must then tell the browsers. Other readings in between, which
// tell nobody, do not hide the change.
func (c *stateCache) refresh() bool {
	c.reading.Lock()
	defer c.reading.Unlock()
	b := c.read()
	changed := !bytes.Equal(b, c.told)
	c.told = b
	return changed
}

func (c *stateCache) drop() { c.mu.Lock(); c.generation++; c.at = time.Time{}; c.mu.Unlock() }

// read reads the machine and returns the result as JSON, to compare it.
func (c *stateCache) read() []byte {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c.mu.Lock()
	generation := c.generation
	seen := c.seen
	prev := c.last
	c.mu.Unlock()
	prevGPU := map[string]*model.GPU{}
	if prev != nil {
		for _, g := range prev.GPUs {
			prevGPU[g.BDF] = g
		}
	}
	s := c.s
	st := &model.State{Version: s.opt.Version, Host: boot.Host(ctx, s.host), GPUs: pci.Discover(s.host)}
	if st.GPUs == nil {
		st.GPUs = []*model.GPU{}
	}
	guests.Fill(s.host, st.GPUs)
	for _, g := range st.GPUs {
		card := s.store.Card(g)
		pci.RememberVariant(g, prevGPU[g.BDF], card.BootPower)
		sriov.Fill(s.host, g, card)
		g.NextVFs = nextVFs(s.host, g, card)
	}
	st.Boot = boot.State(ctx, s.host, st.Host, st.GPUs, s.store.Get(), seen)
	for i, g := range st.GPUs { // without the service nobody will create it
		g.SRIOV.Staged = g.SRIOV.Staged && st.Boot.Cards[i].Next == model.ModeSRIOV
		g.SRIOV.Other = g.SRIOV.Other && !g.SRIOV.Staged
		st.Boot.Cards[i].Ours = atBoot(st, g.BDF, s.store.Card(g).Mode)
	}
	b, _ := json.Marshal(st)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last = st
	if generation == c.generation {
		c.at = time.Now()
	}
	return b
}

// nextVFs is how many VFs the FWDATA that Cefiro has written since this boot brings, when
// they are more than there are. The driver may offer fewer than the firmware declares: then
// it is a limit of the kernel's options, which stays.
func nextVFs(h host.Host, g *model.GPU, card *config.Card) int {
	i := slices.IndexFunc(card.Written, func(w config.Written) bool { return w.Component == model.FWData && w.BootID == host.BootID(h) })
	if i < 0 || g.TotalVFs != g.HWTotalVFs || card.Written[i].VFs <= g.HWTotalVFs {
		return 0
	}
	return card.Written[i].VFs
}

// cards serves the telemetry collector, which asks often and needs little: a
// reading up to a minute old is good enough. After the first one it never waits,
// because a hung card must not stop the readings of the others.
func (c *stateCache) cards() []*model.GPU {
	last, fresh := c.known(time.Minute)
	if last == nil {
		return c.get().GPUs
	}
	if !fresh && c.reading.TryLock() {
		go func() { defer c.reading.Unlock(); c.read() }()
	}
	return last.GPUs
}

func (s *Server) gpu(bdf string) *model.GPU {
	for _, g := range s.state.get().GPUs {
		if g.BDF == bdf {
			return g
		}
	}
	return nil
}
