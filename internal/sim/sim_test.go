package sim

import (
	"testing"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/pci"
)

var _ host.Host = (*Host)(nil)

func TestDemoLooksLikeTheRealThing(t *testing.T) {
	h := Demo("")
	gpus := pci.Discover(h)
	if len(gpus) != 2 {
		t.Fatalf("%d cards", len(gpus))
	}
	g := gpus[0]
	if g.Model != "Arc Pro B50" || g.Board != "Intel" || g.Driver != "xe" || g.TotalVFs != 24 || g.HWTotalVFs != 24 || g.NumVFs != 3 {
		t.Errorf("%+v", g)
	}
	if g.VFWindow != 48<<30 || g.PFBar != 16<<30 || !g.ReBAR || g.ATS != "on" || g.ASPM != "L1" || g.Link.Speed != "32.0 GT/s" || g.Link.Width != 8 {
		t.Errorf("%+v", g)
	}
	if g.Audio != "0000:04:00.0" || g.Upstream != "0000:01:00.0" || g.MEI != "/dev/mei0" || g.Render != "/dev/dri/renderD128" {
		t.Errorf("%+v", g)
	}
	if v := g.VFs[2]; v.BDF != "0000:03:00.3" || v.Driver != "vfio-pci" || v.Bar != 16<<30 || v.IOMMUGroup == g.IOMMUGroup {
		t.Errorf("%+v", v)
	}
	if b := gpus[1]; b.Model != "Arc Pro B60" || b.Board != "ASRock Creator" || b.TotalVFs != 7 || b.NumVFs != 0 || len(b.GroupPeers) != 0 {
		t.Errorf("%+v", b)
	}
	if err := h.WriteAttr(pci.Dev(g.BDF, "sriov_numvfs"), "0"); err == nil {
		t.Error("the VFs were removed while a VM held them")
	}
	for _, id := range []int{101, 102, 103} {
		h.Stop(id)
	}
	if err := h.WriteAttr(pci.Dev(g.BDF, "sriov_numvfs"), "0"); err != nil {
		t.Error(err)
	}
	if g := pci.Read(h, g.BDF); g.NumVFs != 0 {
		t.Errorf("%+v", g)
	}
}
