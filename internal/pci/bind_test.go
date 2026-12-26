package pci_test

import (
	"testing"

	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

func TestRefuseToRebindPhysicalCard(t *testing.T) {
	h := sim.New(sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
	h.Changes()
	e := plan.NewExec(t.Context(), h, nil)
	for _, driver := range []string{"vfio-pci", "none", "xe"} {
		if err := pci.Bind(e, h.Cards[0].BDF, driver); err == nil {
			t.Fatalf("accepted %s for physical card", driver)
		}
	}
	if writes := h.Changes(); len(writes) > 0 {
		t.Fatalf("unexpected writes: %v", writes)
	}
}
