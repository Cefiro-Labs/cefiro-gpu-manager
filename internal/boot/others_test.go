package boot

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

// A setting may serve for several cards. Setting it aside for one of them must not
// change how the others start, or the plan has to say it.
func TestTheOtherCards(t *testing.T) {
	const modprobe = "/etc/modprobe.d/vfio.conf"
	same := []sim.CardOptions{sim.B50(3), sim.B50(0x43)}
	mixed := []sim.CardOptions{sim.B50(3), sim.B60(0x43)}
	recipe := func(ids string) func(*sim.Host) {
		return func(h *sim.Host) { h.Set(modprobe, "options vfio-pci ids="+ids+"\nsoftdep xe pre: vfio-pci\n") }
	}
	old := func(ids string) func(*sim.Host) {
		return func(h *sim.Host) { h.Set(modprobe, "options vfio-pci ids="+ids+"\n") }
	}
	splitsBoth := func(h *sim.Host) {
		h.ArcService()
		h.Set("/usr/local/sbin/arc-mode.sh", "#!/usr/bin/env bash\nfor PF in 0000:03:00.0 0000:43:00.0; do\necho 2 > \"/sys/bus/pci/devices/$PF/sriov_numvfs\"\ndone\n")
	}
	for _, c := range []struct {
		name    string
		opt     sim.Options
		prepare func(*sim.Host)
		before  func(*rig)
		mode    model.Mode // for the first card
		was     model.Mode // of the second
		now     model.Mode
		notice  string // "others-kept", "others", "ids-aside" or none
	}{
		{"ids of both", sim.Options{Cards: same}, recipe("8086:e212,8086:e2f7"), nil, model.ModeXe, model.ModeVFIO, model.ModeVFIO, "others-kept"},
		{"ids of both, to split one", sim.Options{Cards: same}, recipe("8086:e212"), nil, model.ModeSRIOV, model.ModeVFIO, model.ModeVFIO, "others-kept"},
		{"ids of two models", sim.Options{Cards: mixed}, recipe("8086:e212,8086:e211"), nil, model.ModeSRIOV, model.ModeVFIO, model.ModeVFIO, "others-kept"},
		{"ids on the kernel line", sim.Options{Cards: same, Cmdline: "vfio-pci.ids=8086:e212 modprobe.blacklist=xe"}, nil, nil, model.ModeXe, model.ModeVFIO, model.ModeVFIO, "others-kept"},
		{"its own ids are still there", sim.Options{Cards: mixed}, func(h *sim.Host) {
			h.Set(modprobe, "options vfio-pci ids=8086:e212,8086:e211\n")
			h.Set("/etc/modules", "vfio-pci\n")
		}, nil, model.ModeXe, model.ModeVFIO, model.ModeVFIO, ""},
		{"blacklist", sim.Options{Cards: mixed}, func(h *sim.Host) { h.Set(modprobe, "blacklist xe\n") }, nil, model.ModeXe, model.ModeNone, model.ModeNone, "others-kept"},
		{"a service that splits both", sim.Options{Cards: same}, splitsBoth, nil, model.ModeVFIO, model.ModeSRIOV, model.ModeXe, "others"},
		{"a service that splits both, without a driver", sim.Options{Cards: mixed}, splitsBoth, nil, model.ModeNone, model.ModeSRIOV, model.ModeXe, "others"},
		{"forbidden by model on truenas", sim.Options{Platform: model.TrueNAS, Cards: same, Cmdline: "xe.force_probe=!e212"}, nil, nil, model.ModeXe, model.ModeNone, model.ModeXe, "others"},
		{"the brake was holding it", sim.Options{Cards: same}, nil, func(r *rig) {
			r.must(r.mode(model.ModeVFIO, 0x43))
			r.h.Set("/etc/default/grub", strings.Replace(text(r.h, "/etc/default/grub"), "quiet", "quiet cefiro-gpu-manager.off=1", 1))
			r.h.Set("/boot/grub/grub.cfg", strings.ReplaceAll(text(r.h, "/boot/grub/grub.cfg"), "quiet", "quiet cefiro-gpu-manager.off=1"))
		}, model.ModeVFIO, model.ModeXe, model.ModeVFIO, "others"},
		{"saved as split, without the service until now", sim.Options{Cards: same}, nil, func(r *rig) { r.split(0x43) }, model.ModeSRIOV, model.ModeXe, model.ModeSRIOV, "others"},
		// These lists do nothing until the reservation loads vfio-pci.
		{"old ids of both", sim.Options{Cards: same}, old("8086:e212,8086:e2f7"), nil, model.ModeVFIO, model.ModeXe, model.ModeXe, "ids-aside"},
		{"old ids of both, and the other is split", sim.Options{Cards: same}, old("8086:e212"), func(r *rig) {
			r.split(0x43)
			r.must(r.service(true))
		}, model.ModeVFIO, model.ModeSRIOV, model.ModeSRIOV, "ids-aside"},
		{"old ids of the other model", sim.Options{Cards: mixed}, old("8086:e211"), nil, model.ModeVFIO, model.ModeXe, model.ModeXe, "ids-aside"},
		{"old ids on the kernel line", sim.Options{Cards: same, Cmdline: "vfio-pci.ids=8086:e212"}, nil, nil, model.ModeVFIO, model.ModeXe, model.ModeXe, "ids-aside"},
		{"old ids on the kernel line, one by one", sim.Options{Cards: same, Cmdline: "vfio-pci.ids=8086:e212 vfio-pci.ids=8086:e2f7"}, nil, nil, model.ModeVFIO, model.ModeXe, model.ModeXe, "ids-aside"},
		{"old ids on the kernel line of truenas", sim.Options{Platform: model.TrueNAS, Cards: same, Cmdline: "vfio-pci.ids=8086:e212"}, nil, nil, model.ModeVFIO, model.ModeXe, model.ModeXe, "ids-aside"},
		{"old ids on the kernel line of unraid", sim.Options{Platform: model.Unraid, Cards: same, Cmdline: "vfio-pci.ids=8086:e212"}, nil, nil, model.ModeVFIO, model.ModeXe, model.ModeXe, "ids-aside"},
		{"old ids, without a driver", sim.Options{Cards: same}, old("8086:e212"), nil, model.ModeNone, model.ModeXe, model.ModeXe, ""},
		{"old ids that a reservation woke up", sim.Options{Cards: mixed}, nil, func(r *rig) {
			r.must(r.mode(model.ModeVFIO, 3))
			old("8086:e211")(r.h)
			if _, err := r.h.Run(r.Context(), onHost("update-initramfs", "-u")); err != nil {
				r.Fatal(err)
			}
		}, model.ModeXe, model.ModeVFIO, model.ModeVFIO, "others-kept"},
		{"nothing in common", sim.Options{Cards: same}, nil, nil, model.ModeVFIO, model.ModeXe, model.ModeXe, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			fresh := func() *rig {
				var f []func(*sim.Host)
				if c.prepare != nil {
					f = append(f, c.prepare, func(h *sim.Host) { // as whoever wrote the recipe left it
						if _, err := h.Run(t.Context(), onHost("update-initramfs", "-u")); err != nil {
							t.Fatal(err)
						}
						h.Reboot(false)
					})
				}
				r := newRig(t, c.opt, f...)
				if c.before != nil {
					c.before(r)
				}
				return r
			}
			r := fresh()
			if n := r.state().Cards[1].Next; n != c.was {
				t.Fatalf("before: %q", n)
			}
			was := r.disk()
			p := r.mode(c.mode, 3)
			if p.Blocked() {
				t.Fatalf("%+v", p.Notices)
			}
			for _, code := range []string{"others", "others-kept", "ids-aside"} {
				if n := notice(p, code); (n != nil) != (code == c.notice) || n != nil && (n.Ack != (code == "others") || !strings.Contains(n.Body.ES, bdf(0x43)) || code != "ids-aside" && !strings.Contains(n.Body.EN, modeText(c.was).EN)) {
					t.Errorf("%s: %+v", code, p.Notices)
				}
			}
			if n := notice(p, "others"); n != nil && (!strings.Contains(n.Body.ES, "de «"+modeText(c.was).ES+"» a «"+modeText(c.now).ES+"»") || notice(p, "twins") != nil) {
				t.Errorf("%+v", p.Notices)
			}
			broken := r.mode(c.mode, 3)
			broken.Add(plan.Step{Title: script, Run: func(*plan.Exec) error { return errors.New("later failure") }})
			if j := r.apply(broken); j.Status != plan.Failed {
				t.Fatal(j.Status)
			}
			r.sameDisk(was)

			r.must(p)
			if n := r.state().Cards; n[1].Next != c.now || n[0].Next != c.mode {
				t.Errorf("after the plan: %+v", n)
			}
			r.h.Reboot(false)
			if a, b := r.gpu(3).Driver, r.gpu(0x43).Driver; a != drivers[c.mode] || b != drivers[c.now] {
				t.Errorf("started with %q and %q", a, b)
			}
			if a := r.h.BootOverride(bdf(0x44)); c.notice == "others-kept" && c.now == model.ModeVFIO && a != "vfio-pci" {
				t.Errorf("its sound device gets %q", a)
			}
		})
	}
}

// The first reservation is what makes an old list count, and the list may name more
// than cards: the host must not lose its network with it.
func TestAnOldListWithANetworkCard(t *testing.T) {
	const conf, nic = "/etc/modprobe.d/vfio.conf", "/sys/devices/pci0000:00/0000:0a:00.0"
	r := newRig(t, sim.Options{}, func(h *sim.Host) {
		h.Set(conf, "options vfio-pci ids=8086:1572,10de:2204,8086:e212 disable_vga=1\n")
		h.Set(nic+"/vendor", "0x8086\n")
		h.Set(nic+"/device", "0x1572\n")
		h.Link(nic+"/driver", "/sys/bus/pci/drivers/i40e")
		h.Link("/sys/bus/pci/devices/0000:0a:00.0", nic)
	})
	if p := r.mode(model.ModeNone); notice(p, "ids-aside") != nil {
		t.Errorf("nobody loads vfio-pci: %+v", p.Notices)
	}
	p := r.mode(model.ModeVFIO)
	if n := notice(p, "ids-aside"); n == nil || !strings.Contains(n.Body.ES, "0000:0a:00.0: "+conf) || strings.Contains(n.Body.EN, bdf(3)) {
		t.Fatalf("%+v", p.Notices)
	}
	r.must(p)
	want := "# disabled by cefiro-gpu-manager: options vfio-pci ids=8086:1572,10de:2204,8086:e212 disable_vga=1\noptions vfio-pci ids=10de:2204,8086:e212 disable_vga=1\n"
	if got := text(r.h, conf); got != want {
		t.Errorf("%s", got)
	}
	if again := r.mode(model.ModeVFIO); len(again.Steps) != 0 || notice(again, "ids-aside") != nil {
		t.Errorf("%+v", again)
	}
}

// A reservation left behind may be all that loads vfio-pci for another card.
func TestCleanupKeepsTheOtherCard(t *testing.T) {
	r := newRig(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B60(0x43)}})
	r.must(r.mode(model.ModeVFIO, 3))
	r.h.Set("/etc/modprobe.d/vfio.conf", "options vfio-pci ids=8086:e211\n")
	r.h.Cards[0].Opt.Bus, r.h.Cards[0].BDF = 0x23, bdf(0x23)
	r.h.Reboot(true)
	if d := r.gpu(0x43).Driver; d != "vfio-pci" {
		t.Fatalf("%q", d)
	}
	p, err := PlanCleanup(t.Context(), r.h, r.info(), r.self, r.store)
	if err != nil {
		t.Fatal(err)
	}
	r.checkText(p)
	r.must(p)
	r.h.Reboot(false)
	if d := r.gpu(0x43).Driver; d != "vfio-pci" || notice(p, "others-kept") == nil {
		t.Errorf("%q %+v", d, p.Notices)
	}
}

// The reservation that a plan makes for another card, on every system that has
// them, goes away like any other.
func TestAKeptReservationCanBeUndone(t *testing.T) {
	for _, s := range systems {
		if s.image == "" || s.name == "truenas" {
			continue
		}
		t.Run(s.name, func(t *testing.T) {
			s.opt.Cards = []sim.CardOptions{sim.B50(3), sim.B50(0x43)}
			r := newRig(t, s.opt, append(slices.Clone(s.prepare), func(h *sim.Host) {
				h.Set("/etc/modprobe.d/vfio.conf", "options vfio-pci ids=8086:e212\nsoftdep xe pre: vfio-pci\n")
			})...)
			r.must(r.mode(model.ModeXe, 3))
			r.h.Reboot(false)
			if a, b := r.gpu(3).Driver, r.gpu(0x43).Driver; a != "xe" || b != "vfio-pci" {
				t.Fatalf("%q %q", a, b)
			}
			if again := r.mode(model.ModeVFIO, 0x43); len(again.Steps) != 0 {
				t.Errorf("choosing what it already has: %+v", again.Steps)
			}
			p := r.mode(model.ModeXe, 0x43)
			if n := notice(p, "others"); n != nil {
				t.Errorf("%+v", n)
			}
			r.must(p)
			for f := range r.disk() {
				if strings.Contains(f, "cefiro-gpu-manager") {
					t.Errorf("left behind: %s", f)
				}
			}
			// install.sh refuses to uninstall while it is there.
			if d := "/usr/lib/dracut/modules.d/90cefiro-gpu-manager"; r.h.Exists(d) {
				t.Errorf("left behind: %s", d)
			}
			r.h.Reboot(false)
			if a, b := r.gpu(3).Driver, r.gpu(0x43).Driver; a != "xe" || b != "xe" {
				t.Errorf("%q %q", a, b)
			}
		})
	}
}
