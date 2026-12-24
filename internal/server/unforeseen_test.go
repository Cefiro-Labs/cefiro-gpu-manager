package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

// What others do to a card between one look of Cefiro and the next.

func imageOf(i fwimage.Info) string {
	x, _ := fwimage.Parse(fwimage.Build(i))
	return x.SHA256
}

func (b *bench) newer(k model.Component) string {
	b.Helper()
	for _, c := range b.s.fw.State(b.Context(), b.s.gpu(cardA), false).Candidates {
		if c.Image.Component == k && c.Verdict == "upgrade" {
			return c.Image.SHA256
		}
	}
	b.Fatal("nothing to write")
	return ""
}

func parts(n int, mib int64) model.SRIOVConfig {
	q := model.SRIOVConfig{HostQuantumMS: 16, HostTimeoutUS: 16000}
	for range n {
		q.VFs = append(q.VFs, model.VFConfig{VRAMMiB: mib, QuantumMS: 16, TimeoutUS: 16000, Driver: "vfio-pci"})
	}
	return q
}

func applying(q model.SRIOVConfig) string {
	x, _ := json.Marshal(map[string]any{"kind": "sriov.apply", "gpu": cardA, "sriov": q})
	return string(x)
}

// Cefiro keeps its last reading for a day: a plan cannot trust it.
func TestPlansReadAgain(t *testing.T) {
	was := recent
	recent = 0
	defer func() { recent = was }()
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
	code := b.newer(model.FWCode)
	b.h.Cards[0].Flash.Data = sim.Public41B50 // and nobody looks at the card again
	p := b.flash(code, false)
	if n := notice(p.Notices, "fwdata-waits"); n == nil || !n.Ack || notice(p.Notices, "fwdata-kept") != nil {
		t.Errorf("%+v", p.Notices)
	}
	if n := notice(p.AfterDo, "cold-boot"); n == nil || n.Title.ES != "No apagues ni reinicies todavía" {
		t.Errorf("%+v", p.AfterDo)
	}
	for kind, body := range map[string]string{"boot.mode": b.mode(cardA, "sriov", "equal-4"), "boot.params": `{"kind":"boot.params","params":{"pci=noats":true}}`} {
		b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B50(0x43)}})
		b.h.Cards[0].Flash.Data = sim.Public41B50
		p := planOf(t, b.web, b.c, body)
		if !slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return strings.HasPrefix(n.Code, "fwdata-waits") }) {
			t.Errorf("%s: %+v", kind, p.Notices)
		}
	}
}

// A public FWDATA over another public one that waits: the 24 partitions go all the same.
func TestFlashOverWaiting(t *testing.T) {
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
	b.h.Cards[0].Flash.Data = sim.Public41B50
	b.h.Cards[0].Flash.Data.Minor = 39
	b.see()
	p := b.flash(imageOf(sim.Public41B50), false)
	if n := notice(p.Notices, "fwdata-waits"); n == nil || !n.Ack || !strings.Contains(n.Body.ES, "de 24 particiones a 2") {
		t.Errorf("%+v", p.Notices)
	}
	if n := notice(p.AfterDo, "reboot"); n == nil || n.Title.ES != "No reinicies todavía" {
		t.Errorf("%+v", p.AfterDo)
	}
}

// goldenBack leaves a card with four partitions saved, a boot that could not make them
// because something replaced the golden, and the golden written again and waiting.
func goldenBack(t *testing.T, cards ...sim.CardOptions) *bench {
	t.Helper()
	b := newBench(t, sim.Options{Cards: cards, VMs: []sim.VM{{ID: 101, Name: "win11", Devices: []string{"0000:03:00.3"}}}})
	for _, c := range b.h.Cards {
		carryOut(t, b.web, b.c, b.mode(c.BDF, "sriov", "equal-4"))
	}
	if err := b.restart(); err != nil {
		t.Fatal(err)
	}
	for _, c := range b.h.Cards {
		c.Flash.Data = sim.Public41B50
	}
	if b.restart() == nil {
		t.Fatal("four partitions on a card that takes two")
	}
	b.flash(imageOf(sim.GoldenB50), true)
	if g := b.s.gpu(cardA); g.NextVFs != 24 {
		t.Fatalf("%d", g.NextVFs)
	}
	return b
}

// Somebody writes the public one over the golden that Cefiro has just written.
func TestWrittenOver(t *testing.T) {
	b := goldenBack(t, sim.B50(3))
	if p := planOf(t, b.web, b.c, b.mode(cardA, "sriov", "")); p.Blocked() {
		t.Fatalf("they fit after the restart: %+v", p.Notices)
	}
	b.h.Cards[0].Flash.Data = sim.Public41B50
	was := recent
	recent = 0
	p := planOf(t, b.web, b.c, b.mode(cardA, "sriov", "")) // before anybody has looked again
	recent = was
	if !p.Blocked() || notice(p.Notices, "too-many") == nil {
		t.Errorf("%+v", p.Notices)
	}
	b.see()
	if g := b.s.gpu(cardA); g.NextVFs != 0 {
		t.Errorf("%d", g.NextVFs)
	}
	if k := check(t, b.web, b.c, "boot.service"); k == nil || strings.Contains(k.Fix.ES, "No tienes que cambiar nada") {
		t.Errorf("%+v", k)
	}
	if k := check(t, b.web, b.c, "sriov.drift"); k == nil || strings.Contains(k.Fix.ES, "No cambies el reparto") {
		t.Errorf("%+v", k)
	}
	if b.restart() == nil {
		t.Error("they do not fit")
	}
}

// The golden is back on one of two cards: the other one still cannot be split.
func TestGoldenBackOnOneOfTwo(t *testing.T) {
	b := goldenBack(t, sim.B50(3), sim.B50(0x43))
	if k := check(t, b.web, b.c, "boot.service"); k == nil || strings.Contains(k.Fix.ES, "No tienes que cambiar nada") {
		t.Errorf("%+v", k)
	}
	b = goldenBack(t, sim.B50(3))
	if k := check(t, b.web, b.c, "boot.service"); k == nil || !strings.Contains(k.Fix.ES, "No tienes que cambiar nada") {
		t.Errorf("%+v", k)
	}
}

// With the IOMMU off, more room does not create the partitions of the VMs.
func TestGoldenWithoutIOMMU(t *testing.T) {
	b := goldenBack(t, sim.B50(3))
	b.h.Drop("/sys/kernel/iommu_groups")
	b.h.Drop("/sys/bus/pci/devices/" + cardA + "/iommu_group")
	b.see()
	if k := check(t, b.web, b.c, "boot.service"); k == nil || strings.Contains(k.Fix.ES, "No tienes que cambiar nada") {
		t.Errorf("%+v", k)
	}
	if k := check(t, b.web, b.c, "boot.pending"); k != nil {
		t.Errorf("a restart alone does not do it: %+v", k)
	}
	for _, id := range []string{"sriov.drift", "guests.missing"} {
		k := check(t, b.web, b.c, id)
		if k == nil || !strings.Contains(k.Fix.ES, "enciéndela en la BIOS") || strings.Contains(k.Fix.ES, "Aplica otra vez") || strings.Contains(k.Fix.ES, "corrige la dirección") {
			t.Errorf("%s: %+v", id, k)
		}
	}
}

// A kernel that offers no partitions: no restart creates them.
func TestKernelOffersNone(t *testing.T) {
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}, VMs: []sim.VM{{ID: 101, Name: "win11", Devices: []string{"0000:03:00.1"}}}})
	carryOut(t, b.web, b.c, b.mode(cardA, "sriov", "equal-2"))
	if err := b.restart(); err != nil {
		t.Fatal(err)
	}
	b.h.Reboot(false)
	b.h.Set(pci.Dev(cardA, "sriov_totalvfs"), "0\n")
	b.see()
	if k := check(t, b.web, b.c, "guests.missing"); k == nil || strings.Contains(k.Fix.ES, "próximo reinicio") {
		t.Errorf("%+v", k)
	}
}

// A plan that cannot go on does not say that all is in place, nor to restart.
func TestBlockedSaysOnlyThat(t *testing.T) {
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
	carryOut(t, b.web, b.c, b.mode(cardA, "sriov", "equal-4"))
	b.h.Cards[0].Flash.Data = sim.Public41B50
	b.see()
	p := planOf(t, b.web, b.c, b.mode(cardA, "sriov", ""))
	if !p.Blocked() || notice(p.Notices, "nothing") != nil || len(p.AfterDo) != 0 {
		t.Errorf("%v %+v %+v", p.Blocked(), p.Notices, p.AfterDo)
	}
}

// igsc does not come back from one card: the other one does not wait for it, and a plan
// that restarts the machine says what could not be checked.
func TestSilentCard(t *testing.T) {
	was := answerIn
	answerIn = 200 * time.Millisecond
	defer func() { answerIn = was }()
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B50(0x43)}})
	mei := b.s.gpu(cardB).MEI
	end := make(chan struct{})
	b.h.Handle("igsc", func(ctx context.Context, c host.Cmd) (host.Result, error) {
		if slices.Contains(c.Args, mei) {
			<-end
			return host.Result{}, errors.New("timeout")
		}
		return b.h.IGSC(ctx, c)
	})
	old := recent
	recent = 0
	defer func() { recent = old }()
	at := time.Now()
	p := planOf(t, b.web, b.c, b.mode(cardA, "sriov", "equal-2"))
	n := notice(p.Notices, "fwdata-unread-"+cardB)
	if n == nil || p.Blocked() || !strings.Contains(n.Title.ES, cardB) {
		t.Errorf("%+v", p.Notices)
	}
	if p := planOf(t, b.web, b.c, applying(parts(2, 2048))); p.Blocked() || notice(p.Notices, "fwdata-unread-"+cardB) != nil {
		t.Errorf("this one restarts nothing: %+v", p.Notices)
	}
	call(t, b.c, "GET", b.web+"/api/gpus/"+cardA+"/firmware", "")
	if d := time.Since(at); d > 5*time.Second {
		t.Errorf("it waited %s for the other card", d)
	}
	close(end)
}

// hush makes some cards answer igsc with an error, as when their channel is stuck.
func (b *bench) hush(bdfs ...string) {
	var meis []string
	for _, x := range bdfs {
		meis = append(meis, b.s.gpu(x).MEI)
	}
	b.h.Handle("igsc", func(ctx context.Context, c host.Cmd) (host.Result, error) {
		if slices.ContainsFunc(meis, func(m string) bool { return slices.Contains(c.Args, m) }) {
			return host.Result{Code: 1, Stderr: "Error: Failed to initialize device"}, nil
		}
		return b.h.IGSC(ctx, c)
	})
}

// quick makes plans ask the cards every time, and wait little for them.
func quick(t *testing.T) {
	a, r := answerIn, recent
	answerIn, recent = 200*time.Millisecond, 0
	t.Cleanup(func() { answerIn, recent = a, r })
}

// What was known of a card still holds when it stops answering: nothing that was blocked
// goes through, and no warning is lost.
func TestSilentKeepsWhatWasKnown(t *testing.T) {
	quick(t)
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B50(0x43)}})
	carryOut(t, b.web, b.c, b.mode(cardA, "sriov", "equal-2"))
	if err := b.restart(); err != nil {
		t.Fatal(err)
	}
	same := func(what string) {
		t.Helper()
		if p := planOf(t, b.web, b.c, b.mode(cardA, "sriov", "equal-4")); !p.Blocked() {
			t.Errorf("%s: %+v", what, p.Notices)
		}
		p := planOf(t, b.web, b.c, applying(parts(4, 2048)))
		if n := notice(p.Notices, "fwdata-waits"); n == nil || !n.Ack || notice(append(p.Notices, p.AfterDo...), "persist") != nil {
			t.Errorf("%s: %+v %+v", what, p.Notices, p.AfterDo)
		}
		p = planOf(t, b.web, b.c, b.mode(cardB, "vfio", ""))
		if n := notice(p.Notices, "fwdata-waits-"+cardA); n == nil || !n.Ack || notice(p.Notices, "fwdata-unread-"+cardA) != nil {
			t.Errorf("%s: %+v", what, p.Notices)
		}
	}
	b.h.Cards[0].Flash.Data = sim.Public41B50
	b.see()
	same("it answers")
	b.hush(cardA)
	same("it does not")
	b.see()
	same("nor the second time")
}

// The restart that a plan without steps speaks of is a restart as well, and asking twice
// does not make the card have answered.
func TestSilentTwice(t *testing.T) {
	quick(t)
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
	carryOut(t, b.web, b.c, b.mode(cardA, "sriov", "equal-4"))
	b.h.Cards[0].Flash.Data = sim.Public41B50
	b.hush(cardA)
	for i := range 2 {
		p := planOf(t, b.web, b.c, b.mode(cardA, "sriov", ""))
		if len(p.Steps) != 0 || len(p.AfterDo) == 0 || notice(p.Notices, "fwdata-unread") == nil {
			t.Errorf("%d: %d steps, %+v %+v", i, len(p.Steps), p.Notices, p.AfterDo)
		}
		time.Sleep(50 * time.Millisecond)
	}
	recent = time.Minute // a failed reading of a moment ago is no answer
	b.s.fw.State(t.Context(), b.s.gpu(cardA), true)
	if p := planOf(t, b.web, b.c, b.mode(cardA, "sriov", "equal-3")); notice(p.Notices, "fwdata-unread") == nil {
		t.Errorf("%+v", p.Notices)
	}
}

// The driver that lets the temperature limit be moved makes losing its range a loss.
func TestLossOfTemperatureLimit(t *testing.T) {
	for _, patched := range []bool{false, true} {
		b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
		if patched {
			b.h.Cards[0].PatchKernel()
			b.see()
		}
		n := notice(b.flash(imageOf(sim.Public41B50), false).Notices, "loss-temp")
		if patched != (n != nil && n.Ack) {
			t.Errorf("patched %t: %+v", patched, n)
		}
		for _, x := range b.s.fw.State(t.Context(), b.s.gpu(cardA), false).Presets {
			for _, part := range x.Parts {
				if part.Component == model.FWData && part.Status == "change" && patched != strings.Contains(part.Loss.ES, "límite de temperatura que no se puede mover") {
					t.Errorf("patched %t: %s", patched, part.Loss.ES)
				}
			}
		}
	}
}

// Which split is there and which one is saved.
func TestSavedAndPresent(t *testing.T) {
	vms := []sim.VM{{ID: 101, Name: "win11", Devices: []string{"0000:03:00.1"}}}
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}, VMs: vms})
	carryOut(t, b.web, b.c, applying(parts(2, 4096)))
	b.see()
	if s := b.s.gpu(cardA).SRIOV; s.Other || s.Broken {
		t.Errorf("%+v", s)
	}
	// libvirt with managed='yes' gives the device back when the VM stops.
	b.h.Start(101)
	b.h.Stop(101)
	vf := pci.Dev("0000:03:00.1")
	b.h.WriteAttr(vf+"/driver_override", "")
	b.h.WriteAttr(vf+"/driver/unbind", "0000:03:00.1")
	b.h.WriteAttr("/sys/bus/pci/drivers_probe", "0000:03:00.1")
	b.see()
	if s := b.s.gpu(cardA).SRIOV; s.Other || len(s.Drift) == 0 {
		t.Errorf("another driver is not another split: %+v", s)
	}
	b.h.WriteAttr(pci.Dev(cardA, "sriov_numvfs"), "0")
	b.h.WriteAttr(pci.Dev(cardA, "sriov_numvfs"), "4")
	b.see()
	if s := b.s.gpu(cardA).SRIOV; !s.Other {
		t.Errorf("%+v", s)
	}
}

// Partitions made by a script that set their memory too early exist and do not work.
func TestBrokenPartitions(t *testing.T) {
	h := sim.New(sim.Options{Platform: model.Debian, Kernel: "7.0", Cards: []sim.CardOptions{sim.B50(3)}})
	web, c, s := start(t, func(o *Options) { o.Open, o.Host = true, h })
	for n := 1; n <= 3; n++ {
		h.WriteAttr(fmt.Sprintf("/sys/kernel/debug/dri/%s/gt0/vf%d/lmem_quota", cardA, n), fmt.Sprint(int64(4)<<30))
	}
	h.WriteAttr(pci.Dev(cardA, "sriov_numvfs"), "3")
	s.state.drop()
	if g := s.gpu(cardA); !g.SRIOV.Broken || g.SRIOV.Other {
		t.Errorf("%+v", g.SRIOV)
	}
	if k := check(t, web.URL, c, "sriov.drift"); k == nil || !strings.Contains(k.Title.ES, "no funcionan") {
		t.Errorf("%+v", k)
	}
}

// Who creates the partitions at boot.
func TestWhoSplits(t *testing.T) {
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
	b.h.Set("/usr/local/sbin/b50.sh", "#!/bin/bash\necho 3 > /sys/bus/pci/devices/0000:03:00.0/sriov_numvfs\n")
	b.h.Set("/etc/systemd/system/b50-vfs.service", "[Service]\nType=oneshot\nExecStart=/usr/local/sbin/b50.sh\n")
	b.h.Link("/etc/systemd/system/multi-user.target.wants/b50-vfs.service", "/etc/systemd/system/b50-vfs.service")
	b.see()
	card := func() model.BootCard { return b.s.state.get().Boot.Cards[0] }
	if c := card(); c.Next != model.ModeSRIOV || c.Ours {
		t.Errorf("%+v", c)
	}
	carryOut(t, b.web, b.c, b.mode(cardA, "sriov", "equal-3"))
	b.see()
	if c := card(); c.Next != model.ModeSRIOV || !c.Ours {
		t.Errorf("%+v", c)
	}
}
