package firmware

import (
	"slices"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/sim"
)

func TestB65AndB65SuperPresets(t *testing.T) {
	t.Run("ASRock B65 Creator gets G31 FW code, OPROM and board FWDATA", func(t *testing.T) {
		b := setup(t, sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B65(3)}},
			fwimage.Info{Component: model.FWCode, Major: 31, Minor: 1062, ArbSVN: 2, VCN: 2, HWSku: 8},
			fwimage.Info{Component: model.OpromCode, Major: 23, Minor: 1066, Date: "2026-02-11"},
			sim.ASRockB65v3,
		)
		g := pci.Read(b.h, "0000:03:00.0")
		st := b.m.State(t.Context(), g, true)
		if !st.Available || len(st.Presets) == 0 {
			t.Fatalf("state: %+v", st)
		}
		byPart := map[model.Component]model.FWPresetPart{}
		for _, p := range st.Presets[0].Parts {
			byPart[p.Component] = p
		}
		if byPart[model.FWCode].Version != "31.1062" || byPart[model.FWCode].Status != "change" {
			t.Errorf("fwcode: %+v", byPart[model.FWCode])
		}
		if byPart[model.FWData].Version != "203.3" || byPart[model.FWData].Status != "change" {
			t.Errorf("fwdata: %+v", byPart[model.FWData])
		}
		if byPart[model.OpromCode].Version != "23.1066" || byPart[model.OpromCode].Status != "change" {
			t.Errorf("opromcode: %+v", byPart[model.OpromCode])
		}
		if !slices.ContainsFunc(b.m.Images(), func(img *model.Image) bool {
			return img.Component == model.FWCode && strings.Contains(img.Board, "B65 Super")
		}) {
			t.Errorf("G31 fwcode board label does not mention B65 Super")
		}
	})

	t.Run("B65 Super unpublished partner board gets G31 FW code and OPROM, explains missing FWDATA", func(t *testing.T) {
		b := setup(t, sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B65Super(3)}})
		g := pci.Read(b.h, "0000:03:00.0")
		if g.Model != "Arc Pro B65 Super" {
			t.Fatalf("got model %q", g.Model)
		}
		st := b.m.State(t.Context(), g, true)
		if !st.Available || len(st.Presets) == 0 {
			t.Fatalf("state: %+v", st)
		}
		byPart := map[model.Component]model.FWPresetPart{}
		for _, p := range st.Presets[0].Parts {
			byPart[p.Component] = p
		}
		if byPart[model.FWCode].Version != "31.1062" || byPart[model.FWCode].Status != "change" {
			t.Errorf("fwcode: %+v", byPart[model.FWCode])
		}
		if byPart[model.OpromCode].Version != "23.1066" || byPart[model.OpromCode].Status != "change" {
			t.Errorf("opromcode: %+v", byPart[model.OpromCode])
		}
		if byPart[model.FWData].Status != "none" {
			t.Errorf("fwdata: %+v", byPart[model.FWData])
		}
		if !strings.Contains(st.BoardNote.EN, "Intel does not publish") {
			t.Errorf("boardNote: %+v", st.BoardNote)
		}
		p, err := b.m.PlanGuard(t.Context(), []*model.GPU{g}, true)
		if err != nil {
			t.Fatalf("PlanGuard: %v", err)
		}
		if len(p.Changes) == 0 || !strings.Contains(p.Changes[0].Note.EN, "8086:e222") || !strings.Contains(p.Changes[0].Note.ES, "8086:e222") {
			t.Errorf("PlanGuard note did not mention shared 8086:e222: %+v", p.Changes)
		}
	})
}
