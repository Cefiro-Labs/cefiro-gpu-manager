package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

const (
	cardA = "0000:03:00.0"
	cardB = "0000:43:00.0"
)

// bench is a machine whose firmware others change too.
type bench struct {
	*testing.T
	h   *sim.Host
	s   *Server
	c   *http.Client
	web string
}

func newBench(t *testing.T, o sim.Options) *bench {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	o.Platform, o.Kernel = model.Debian, "7.2"
	b := &bench{T: t, h: sim.New(o)}
	web, c, s := start(t, func(o *Options) { o.Open, o.Host, o.Self = true, b.h, boot.Self{Binary: self} })
	b.web, b.c, b.s = web.URL, c, s
	if err := s.fw.Seed(sim.DemoImages()...); err != nil {
		t.Fatal(err)
	}
	b.see()
	return b
}

// see has Cefiro look at everything again.
func (b *bench) see() {
	b.s.state.drop()
	for _, g := range b.s.state.get().GPUs {
		call(b.T, b.c, "GET", b.web+"/api/gpus/"+g.BDF+"/firmware?refresh=1", "")
	}
	b.s.state.drop()
}

func (b *bench) mode(bdf, mode, preset string) string {
	return fmt.Sprintf(`{"kind":"boot.mode","gpu":"%s","mode":"%s","preset":"%s"}`, bdf, mode, preset)
}

// restart goes through a boot, and tells whether the service could do its part.
func (b *bench) restart() error {
	b.h.Reboot(false)
	err := boot.Provision(b.Context(), b.h, b.s.store.Get(), nil)
	b.h.Set("/run/units/"+boot.Unit, map[bool]string{true: "active\n", false: "failed\n"}[err == nil])
	b.see()
	return err
}

// flash plans the writing of an image, and does it.
func (b *bench) flash(sha string, do bool) *plan.Plan {
	b.Helper()
	call(b.T, b.c, "POST", b.web+"/api/gpus/"+cardA+"/firmware/protect", `{"protected":false}`)
	p := planOf(b.T, b.web, b.c, fmt.Sprintf(`{"kind":"firmware.flash","gpu":"%s","images":["%s"]}`, cardA, sha))
	if !do {
		return p
	}
	a := plan.Approval{Phrase: p.Phrase}
	for _, n := range p.Notices {
		if n.Ack {
			a.Acks = append(a.Acks, n.Code)
		}
	}
	x, _ := json.Marshal(a)
	code, body := call(b.T, b.c, "POST", b.web+"/api/plans/"+p.ID+"/apply", string(x))
	var j plan.Job
	for _ = json.Unmarshal([]byte(body), &j); code == 200 && j.Status == plan.Running; _ = json.Unmarshal([]byte(body), &j) {
		time.Sleep(10 * time.Millisecond)
		code, body = call(b.T, b.c, "GET", b.web+"/api/jobs/"+j.ID, "")
	}
	if j.Status != plan.Done {
		b.Fatalf("%d %s", code, body)
	}
	b.see()
	return p
}

func notice(list []plan.Notice, code string) *plan.Notice {
	if i := slices.IndexFunc(list, func(n plan.Notice) bool { return n.Code == code }); i >= 0 {
		return &list[i]
	}
	return nil
}

// The machine restarts whole: what waits in one card matters for the plans of another.
func TestTwoCardsWaiting(t *testing.T) {
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B50(0x43)}})
	b.h.Cards[1].Flash.Data = sim.Public41B50
	b.see()
	p := planOf(t, b.web, b.c, b.mode(cardA, "sriov", "equal-3"))
	n, end := notice(p.Notices, "fwdata-waits-"+cardB), notice(p.AfterDo, "reboot")
	if p.Blocked() || n == nil || !n.Ack || !strings.Contains(n.Title.ES, cardB) {
		t.Errorf("%+v", p.Notices)
	}
	if end == nil || end.Title.ES != "No reinicies todavía" || !strings.Contains(end.Body.ES, cardB) {
		t.Errorf("%+v", p.AfterDo)
	}

	b.h.Cards[0].Flash.Data = sim.Public41B50
	b.see()
	codes := map[string]bool{}
	for _, n := range planOf(t, b.web, b.c, `{"kind":"boot.params","params":{"pci=noats":true}}`).Notices {
		if codes[n.Code] {
			t.Errorf("the page cannot show two notices with the same code: %s", n.Code)
		}
		codes[n.Code] = true
	}
	if !codes["fwdata-waits-"+cardA] || !codes["fwdata-waits-"+cardB] {
		t.Errorf("%v", codes)
	}
}

// Writing another part ends in the restart that takes the partitions away.
func TestFlashWithFirmwareWaiting(t *testing.T) {
	image := func(b *bench, k model.Component) string {
		for _, c := range b.s.fw.State(t.Context(), b.s.gpu(cardA), false).Candidates {
			if c.Image.Component == k && c.Verdict == "upgrade" {
				return c.Image.SHA256
			}
		}
		t.Fatal("nothing to write")
		return ""
	}
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
	if p := b.flash(image(b, model.FWCode), false); notice(p.Notices, "fwdata-waits") != nil {
		t.Errorf("nothing waits yet: %+v", p.Notices)
	}
	b.h.Cards[0].Flash.Data = sim.Public41B50
	b.see()
	for k, x := range map[model.Component][2]string{model.FWCode: {"cold-boot", "No apagues ni reinicies todavía"}, model.OpromCode: {"reboot", "No reinicies todavía"}} {
		p := b.flash(image(b, k), false)
		if n := notice(p.Notices, "fwdata-waits"); n == nil || !n.Ack || !strings.Contains(n.Body.ES, "de 24 particiones a 2") {
			t.Errorf("%s: %+v", k, p.Notices)
		}
		if n := notice(p.AfterDo, x[0]); n == nil || n.Title.ES != x[1] || n.Fix.Empty() {
			t.Errorf("%s: %+v", k, p.AfterDo)
		}
	}
	golden, _ := fwimage.Parse(fwimage.Build(sim.GoldenB50))
	if p := b.flash(golden.SHA256, false); notice(p.Notices, "fwdata-waits") != nil {
		t.Errorf("this is what avoids it: %+v", p.Notices)
	}
	b.h.Cards[0].Survive()
	b.see()
	if p := b.flash(image(b, model.FWCode), false); notice(p.AfterDo, "cold-boot") == nil || strings.Contains(notice(p.AfterDo, "cold-boot").Title.ES, "todavía") {
		t.Errorf("a card in rescue mode needs the power cut: %+v", p.AfterDo)
	}
}

// A split made now has to outlast the restart, or say that it may not.
func TestApplyWithFirmwareWaiting(t *testing.T) {
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
	carryOut(t, b.web, b.c, b.mode(cardA, "sriov", "equal-2"))
	if err := b.restart(); err != nil {
		t.Fatal(err)
	}
	apply := func(n int) *plan.Plan {
		q := model.SRIOVConfig{HostQuantumMS: 16, HostTimeoutUS: 16000}
		for range n {
			q.VFs = append(q.VFs, model.VFConfig{VRAMMiB: 2048, QuantumMS: 16, TimeoutUS: 16000, Driver: "vfio-pci"})
		}
		x, _ := json.Marshal(map[string]any{"kind": "sriov.apply", "gpu": cardA, "sriov": q})
		return planOf(t, b.web, b.c, string(x))
	}
	stays := func(p *plan.Plan) *plan.Notice {
		if n := notice(p.AfterDo, "persist"); n != nil {
			return n
		}
		return notice(p.Notices, "persist")
	}
	if p := apply(4); notice(p.Notices, "fwdata-waits") != nil || stays(p) == nil || !strings.Contains(stays(p).Title.ES, "volverán solas") {
		t.Errorf("%+v %+v", p.Notices, p.AfterDo)
	}
	b.h.Cards[0].Flash.Data = sim.Public41B50
	b.see()
	if p := apply(4); p.Blocked() || notice(p.Notices, "fwdata-waits") == nil || !notice(p.Notices, "fwdata-waits").Ack || stays(p) != nil {
		t.Errorf("four do not fit in two after the restart: %+v %+v", p.Notices, p.AfterDo)
	}
	if p := apply(2); notice(p.Notices, "fwdata-waits") != nil || notice(p.AfterDo, "persist-not") != nil {
		t.Errorf("two do: %+v %+v", p.Notices, p.AfterDo)
	}
}

// The golden is back but not in force: the saved split needs no change, only the restart.
func TestSplitWaitsForItsFirmware(t *testing.T) {
	b := newBench(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
	carryOut(t, b.web, b.c, b.mode(cardA, "sriov", "equal-4"))
	if err := b.restart(); err != nil {
		t.Fatal(err)
	}
	b.h.Cards[0].Flash.Data = sim.Public41B50 // fwupd
	if err := b.restart(); err == nil {
		t.Fatal("four in two")
	}
	golden, _ := fwimage.Parse(fwimage.Build(sim.GoldenB50))
	b.flash(golden.SHA256, true)
	if n := b.s.gpu(cardA).NextVFs; n != 24 {
		t.Fatalf("%d", n)
	}
	for id, want := range map[string]string{"boot.service": "No tienes que cambiar nada", "sriov.drift": "No cambies el reparto"} {
		if k := check(t, b.web, b.c, id); k == nil || !strings.Contains(k.Fix.ES, want) {
			t.Errorf("%s: %+v", id, k)
		}
	}
	if p := planOf(t, b.web, b.c, b.mode(cardA, "sriov", "")); p.Blocked() {
		t.Errorf("%+v", p.Notices)
	}
	if err := b.restart(); err != nil || len(b.s.gpu(cardA).VFs) != 4 || b.s.gpu(cardA).NextVFs != 0 {
		t.Errorf("%v %d", err, len(b.s.gpu(cardA).VFs))
	}
}

// On Intel the option may be there and VT-d still off in the BIOS.
func TestIntelWithoutVTd(t *testing.T) {
	b := newBench(t, sim.Options{Intel: true, Cards: []sim.CardOptions{sim.B50(3)}})
	off := func() {
		b.h.Drop("/sys/kernel/iommu_groups")
		b.h.Drop("/sys/bus/pci/devices/" + cardA + "/iommu_group")
		b.see()
	}
	off()
	carryOut(t, b.web, b.c, fmt.Sprintf(`{"kind":"boot.mode","gpu":"%s","mode":"sriov","preset":"equal-2","params":{"intel_iommu=on":true}}`, cardA))
	b.h.Reboot(false)
	b.h.Set("/run/units/"+boot.Unit, "failed\n")
	off()
	if p := planOf(t, b.web, b.c, b.mode(cardA, "vfio", "")); !p.Blocked() {
		t.Errorf("%+v", p.Notices)
	}
}

// Several plans in a row before a restart: the split that would be created is said.
func TestAnotherSplitSaved(t *testing.T) {
	const at = cardA
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	web, c, s := start(t, func(o *Options) { o.Open, o.Self = true, boot.Self{Binary: self} })
	b := &bench{T: t, s: s, c: c, web: web.URL}
	carryOut(t, b.web, c, b.mode(at, "sriov", "whole"))
	carryOut(t, b.web, c, b.mode(at, "vfio", ""))
	s.state.drop()
	if !s.gpu(at).SRIOV.Other {
		t.Error("nothing says that the saved one is another")
	}
}

// The VM of the demo has the graphics of the card and not its sound.
func TestWithoutSound(t *testing.T) {
	web, c, _ := start(t, func(o *Options) { o.Open = true })
	p := planOf(t, web.URL, c, fmt.Sprintf(`{"kind":"boot.mode","gpu":"%s","mode":"vfio"}`, cardB))
	if n := notice(p.AfterDo, "vm"); n == nil || !strings.Contains(n.Title.ES, "win11-games") || !strings.Contains(n.Body.ES, "0000:44:00.0") {
		t.Errorf("%+v", p.AfterDo)
	}
}
