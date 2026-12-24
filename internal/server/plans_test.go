package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

// planOf asks for one without carrying it out.
func planOf(t *testing.T, web string, c *http.Client, request string) *plan.Plan {
	t.Helper()
	code, b := call(t, c, "POST", web+"/api/plans", request)
	var p plan.Plan
	if err := json.Unmarshal([]byte(b), &p); code != 200 || err != nil {
		t.Fatalf("%s: %d %v %s", request, code, err, b)
	}
	return &p
}

func checks(t *testing.T, web string, c *http.Client) []model.Check {
	t.Helper()
	code, b := call(t, c, "GET", web+"/api/doctor", "")
	var out []model.Check
	if err := json.Unmarshal([]byte(b), &out); err != nil || code != http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	return out
}

func check(t *testing.T, web string, c *http.Client, id string) *model.Check {
	t.Helper()
	for _, k := range checks(t, web, c) {
		if k.ID == id && k.Status != "ok" {
			return &k
		}
	}
	return nil
}

// A split that the last boot could not create is not done, and restarting again is
// not the way out. One chosen since then is another matter.
func TestAfterAFailedBoot(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := sim.New(sim.Options{Platform: model.Debian, Kernel: "7.2", Cards: []sim.CardOptions{sim.B50(3)}})
	web, c, s := start(t, func(o *Options) { o.Open, o.Host, o.Self = true, h, boot.Self{Binary: self} })
	const choose = `{"kind":"boot.mode","gpu":"0000:03:00.0","mode":"sriov","preset":"%s"}`
	carryOut(t, web.URL, c, fmt.Sprintf(choose, "equal-2"))
	s.state.drop()
	drift := func() string {
		for _, k := range checks(t, web.URL, c) {
			if k.ID == "sriov.drift" {
				return k.Status
			}
		}
		return ""
	}
	if got := drift(); got != "" {
		t.Errorf("nothing is missing yet, and it says %q", got)
	}
	h.Reboot(false)
	h.Set("/run/units/"+boot.Unit, "failed\n")
	s.state.drop()
	if got := drift(); got != "fail" {
		t.Errorf("after the restart: %q", got)
	}
	carryOut(t, web.URL, c, fmt.Sprintf(choose, "equal-3"))
	s.state.drop()
	if got := drift(); got != "" || check(t, web.URL, c, "boot.pending") == nil {
		t.Errorf("with another split: %q", got)
	}
}

// Unraid and TrueNAS have nobody to ask whether the boot service failed.
func TestAfterAFailedBootWithoutSystemd(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, system := range []model.Platform{model.Unraid, model.TrueNAS} {
		t.Run(string(system), func(t *testing.T) {
			h := sim.New(sim.Options{Platform: system, Kernel: "7.2", Cards: []sim.CardOptions{sim.B50(3)}})
			web, c, s := start(t, func(o *Options) {
				o.Open, o.Host, o.Self = true, h, boot.Self{Binary: self, DataDir: "/mnt/tank/cefiro-gpu-manager"}
			})
			const at = "0000:03:00.0"
			provision := func(fail bool) {
				t.Helper()
				h.Reboot(false)
				cfg := s.store.Get()
				if fail {
					cfg.Cards[at].SRIOV.VFs[0].VRAMMiB = 1 << 20
				}
				if err := boot.Provision(t.Context(), h, cfg, nil); (err != nil) != fail {
					t.Fatal(err)
				}
				s.state.drop()
			}
			carryOut(t, web.URL, c, `{"kind":"boot.mode","gpu":"`+at+`","mode":"sriov","preset":"equal-2"}`)
			for range 2 {
				provision(true)
				if check(t, web.URL, c, "boot.pending") != nil || check(t, web.URL, c, "boot.service") == nil {
					t.Error("Diagnostics sends to restart again")
				}
			}
			provision(false)
			if k := check(t, web.URL, c, "boot.service"); k != nil {
				t.Errorf("once it works: %+v", k)
			}
		})
	}
}

// A kernel option changed after the failure has to be tried, and that takes a restart.
func TestAfterAFailedBootWithAChange(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := sim.New(sim.Options{Platform: model.Debian, Kernel: "7.2", Cards: []sim.CardOptions{sim.B50(3)}})
	web, c, s := start(t, func(o *Options) { o.Open, o.Host, o.Self = true, h, boot.Self{Binary: self} })
	const at = "0000:03:00.0"
	carryOut(t, web.URL, c, `{"kind":"boot.mode","gpu":"`+at+`","mode":"sriov","preset":"equal-2"}`)
	h.Reboot(false)
	h.Set("/run/units/"+boot.Unit, "failed\n")
	carryOut(t, web.URL, c, `{"kind":"boot.params","params":{"pci=noats":true}}`)
	s.state.drop()
	if check(t, web.URL, c, "boot.pending") == nil {
		t.Error("nothing says that a restart is waiting")
	}
}

// With another split waiting, the partitions there are now are not the last word.
func TestWithASplitWaiting(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := sim.Demo(model.Proxmox)
	web, c, s := start(t, func(o *Options) { o.Open, o.Host, o.Self = true, h, boot.Self{Binary: self} })
	const at, choose = "0000:03:00.0", `{"kind":"boot.mode","gpu":"0000:03:00.0","mode":"%s","preset":"%s"}`
	carryOut(t, web.URL, c, fmt.Sprintf(choose, "sriov", "equal-4"))

	// Another mode before the restart: nobody has changed the split there is.
	for _, mode := range []string{"vfio", "xe"} {
		carryOut(t, web.URL, c, fmt.Sprintf(choose, mode, ""))
		s.state.drop()
		if k := check(t, web.URL, c, "sriov.drift"); k != nil || check(t, web.URL, c, "boot.pending") == nil {
			t.Errorf("%s: %+v", mode, k)
		}
	}

	// And without the service, nobody will create it.
	carryOut(t, web.URL, c, fmt.Sprintf(choose, "sriov", "equal-2"))
	carryOut(t, web.URL, c, `{"kind":"boot.service","install":false}`)
	s.state.drop()
	if g := s.gpu(at); g.SRIOV.Staged || check(t, web.URL, c, "sriov.drift") != nil {
		t.Errorf("staged %t", g.SRIOV.Staged)
	}
}

// A plan that ends in a restart does not push towards it while that restart would
// take partitions away.
func TestPlansWithFirmwareWaiting(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := sim.New(sim.Options{Platform: model.Debian, Kernel: "7.2", Cards: []sim.CardOptions{sim.B50(3)}})
	h.Cards[0].Flash.Data = sim.Public41B50
	web, c, _ := start(t, func(o *Options) { o.Open, o.Host, o.Self = true, h, boot.Self{Binary: self} })
	const choose = `{"kind":"boot.mode","gpu":"0000:03:00.0","mode":"%s","preset":"%s"}`
	if p := planOf(t, web.URL, c, fmt.Sprintf(choose, "sriov", "equal-3")); !p.Blocked() || len(p.Steps) > 0 {
		t.Errorf("three do not fit in two: %+v", p.Notices)
	}
	for _, q := range []string{fmt.Sprintf(choose, "sriov", "equal-2"), fmt.Sprintf(choose, "vfio", ""), `{"kind":"boot.params","params":{"pci=noats":true}}`} {
		p := planOf(t, web.URL, c, q)
		i := slices.IndexFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "fwdata-waits" })
		if p.Blocked() || i < 0 || !p.Notices[i].Ack || !strings.Contains(p.Notices[i].Body.ES, "de 24 particiones a 2") {
			t.Errorf("%s: %+v", q, p.Notices)
		}
		for _, n := range p.AfterDo {
			if strings.Contains(n.Title.ES, "cuando te venga bien") {
				t.Errorf("%s: %+v", q, n)
			}
		}
	}
}

// Nothing can be written over an FWDATA until it starts: first the way back.
func TestUnknownFirmwareWaiting(t *testing.T) {
	const at = "0000:03:00.0"
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := sim.New(sim.Options{Platform: model.Debian, Kernel: "7.2", Cards: []sim.CardOptions{sim.B50(3)}})
	web, c, s := start(t, func(o *Options) { o.Open, o.Host, o.Self = true, h, boot.Self{Binary: self} })
	call(t, c, "GET", web.URL+"/api/gpus/"+at+"/firmware", "") // Cefiro has seen what it had
	h.Cards[0].Flash.Data = sim.Public41B50                    // and then somebody else changes it
	h.Cards[0].Flash.Data.Minor = 43
	s.state.drop()
	call(t, c, "GET", web.URL+"/api/gpus/"+at+"/firmware?refresh=1", "")
	p := planOf(t, web.URL, c, `{"kind":"boot.mode","gpu":"0000:03:00.0","mode":"vfio"}`)
	if n := notice(p.Notices, "fwdata-waits"); n == nil || !strings.Contains(n.Body.ES, "Ten antes en la biblioteca") || strings.Contains(n.Body.ES, "reinicia después") {
		t.Errorf("%+v", p.Notices)
	}
	if n := notice(p.AfterDo, "reboot"); n == nil || n.Title.ES != "No reinicies todavía" {
		t.Errorf("%+v", p.AfterDo)
	}
}
