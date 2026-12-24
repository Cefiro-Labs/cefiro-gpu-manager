package firmware

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/sim"
)

// TestEveryHistory goes through every short history of a card: others write its FWDATA,
// Cefiro does, the machine restarts, a VM takes the card, somebody looks at the page. What
// the page says is compared with what the card really has. CEFIRO_GPU_MANAGER_HISTORY sets how many
// events each history has.
func TestEveryHistory(t *testing.T) {
	t.Parallel()
	long := 3
	if n, err := strconv.Atoi(os.Getenv("CEFIRO_GPU_MANAGER_HISTORY")); err == nil {
		long = n
	}
	base := golden(t) // all of them share its library, which takes time to make
	public, b60 := sim.B50(3), sim.B60(3)
	public.FWData = sim.Public41B50
	for _, c := range []struct {
		name  string
		card  sim.CardOptions
		write []fwimage.Info // what others write, and Cefiro if it has it
	}{
		{"golden", sim.B50(3), []fwimage.Info{sim.GoldenB50, sim.Public41B50, later(sim.Public41B50, 43)}},
		{"public", public, []fwimage.Info{sim.GoldenB50, sim.Public41B50, later(sim.Public41B50, 43)}},
		{"B60", b60, []fwimage.Info{sim.ASRockB60v7, later(b60.FWData, 49)}},
	} {
		events := []string{"look", "restart", "vm"}
		for i, w := range c.write {
			events = append(events, fmt.Sprintf("others %d", i))
			if base.m.item(sha(w)) != nil {
				events = append(events, fmt.Sprintf("Cefiro %d", i))
			}
		}
		total := 1
		for range long {
			total *= len(events)
		}
		failed := 0
		if c.name == "golden" { // longer ones that went wrong once
			for _, h := range []string{"others 2, look, restart, others 0", "Cefiro 1, others 0, restart, others 1"} {
				failed += story(t, base, c.card, c.write, strings.Split(h, ", "), true)
			}
		}
		for n := range total {
			var todo []string
			for k := n; len(todo) < long; k /= len(events) {
				todo = append(todo, events[k%len(events)])
			}
			for _, known := range []bool{true, false} {
				if failed == 12 {
					t.Fatal("and more")
				}
				failed += story(t, base, c.card, c.write, todo, known)
			}
		}
	}
}

func story(t *testing.T, base *bench, card sim.CardOptions, write []fwimage.Info, todo []string, known bool) (failed int) {
	t.Helper()
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(base.m.notesPath())
	h := sim.New(sim.Options{Cards: []sim.CardOptions{card}})
	m, err := New(h, base.m.dir, store)
	if err != nil {
		t.Fatal(err)
	}
	m.pause, m.patience, m.quiet = base.m.pause, base.m.patience, base.m.quiet
	b := &bench{T: t, h: h, m: m, store: store}
	c := h.Cards[0]

	told := known // a look or a restart since the last write: it can be known
	ours := false // Cefiro has written in this boot, and asks for a restart whatever it was
	twin := false // others wrote one that shares its number with another image
	saw := 0      // the number seen last
	look := func(when string) *model.FirmwareState {
		st := b.state()
		has, runs := c.Flash.Data, c.Running.Data
		p := st.Profile
		if st.Available {
			told = true
		}
		said := func(problem string) {
			if failed++; failed > 1 {
				return
			}
			t.Errorf("known %t, %v, %s: %s\nit has 203.%d with %d VFs and runs with %d\nparts %s, profile %+v, pending %v\n%s",
				known, todo, when, problem, has.Minor, has.VFs, runs.VFs, versions(st), p, st.RestartPending, st.Reason.ES)
		}
		if !told || p == nil || twin && (saw == 0 || saw == 37) && has.VFs != runs.VFs { // nor can it be told from its twin
			return st
		}
		due := slices.Contains(st.RestartPending, model.FWData)
		warned := strings.Contains(st.Reason.ES, "pueden cambiar al reiniciar") || strings.Contains(st.Reason.ES, "pasará de ofrecer")
		if st.Available && !strings.HasSuffix(versions(st), fmt.Sprintf(" 203.%d", has.Minor)) {
			said("other versions")
		}
		if p.Golden && has.VFs != 24 {
			said("false golden")
		}
		if p.VFs >= 0 && p.VFs != has.VFs && !due && !warned {
			said("other partitions")
		}
		if has.VFs < runs.VFs && !due && !warned {
			said("nobody says what the restart takes")
		}
		if to, yes := Shrinks(b.gpu(), st); due && has.VFs < runs.VFs != yes && p.VFs >= 0 || due && has.VFs < runs.VFs && !yes || yes && to >= 0 && to != has.VFs {
			said(fmt.Sprintf("the restart takes partitions: %t, to %d", yes, to))
		}
		if due && has.SHA256 == runs.SHA256 && has.Minor == runs.Minor && !twin && !ours {
			said("a restart that is not due")
		}
		if st.Available {
			saw = has.Minor
		}
		return st
	}
	if known {
		look("at first")
	}
	for i, e := range todo {
		what, arg, _ := strings.Cut(e, " ")
		at, _ := strconv.Atoi(arg)
		when := fmt.Sprintf("event %d", i+1)
		switch what {
		case "look":
			look(when)
		case "restart":
			h.Reboot(false)
			told, ours = true, false
		case "vm":
			if b.gpu().Driver == "xe" {
				b.give()
			}
			look(when)
		case "others":
			c.Flash.Data = write[at]
			told, twin = false, write[at].Minor == 37
		case "Cefiro":
			if b.gpu().Driver != "xe" {
				return failed // it cannot
			}
			look(when + ", for the plan")
			it := m.item(sha(write[at]))
			a := m.attempt(it)
			c.Flash.Data = write[at]
			if err := m.record(b.gpu(), a, version{Major: write[at].Major, Minor: write[at].Minor}); err != nil {
				t.Fatal(err)
			}
			told, twin, ours, saw = true, false, true, write[at].Minor
		}
	}
	look("in the end")
	// Whatever has happened, after two restarts there is nothing left to say.
	for range 2 {
		h.Reboot(false)
		b.state()
	}
	if st := look("two restarts later"); len(st.RestartPending) > 0 || st.Profile == nil || st.Profile.VFs != c.Flash.Data.VFs || st.Profile.Golden != (c.Flash.Data.VFs == 24) {
		t.Errorf("known %t, %v: in the end %+v, pending %v, and it has %d VFs", known, todo, st.Profile, st.RestartPending, c.Flash.Data.VFs)
		failed++
	}
	return min(failed, 1)
}
