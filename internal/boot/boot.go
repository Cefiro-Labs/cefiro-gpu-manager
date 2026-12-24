// Package boot decides what happens to each card when the host starts: which
// driver takes it, and who splits it before the guests start.
package boot

import (
	"context"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
)

// State reads how the host starts.
func State(ctx context.Context, h host.Host, info model.HostInfo, gpus []*model.GPU, cfg *config.Config, seen Seen) model.BootState {
	m := read(ctx, h, info, gpus)
	m.seen = seen
	why := m.why()
	st := model.BootState{Supported: why.Empty(), Reason: why, Bootloader: m.loader, Params: []model.KernelParam{}, Cards: []model.BootCard{}, Stale: m.leftBehind()}
	switch {
	case m.image != nil:
		st.Initramfs = m.image.name
	case info.Platform == model.TrueNAS:
		st.Initramfs = "initramfs-tools"
	}
	if info.Problem == "" {
		st.Params = append(st.Params, m.params()...)
		st.Service = m.serviceState()
	}
	for _, g := range gpus {
		b := model.BootCard{BDF: g.BDF, Now: now(g), Next: m.next(g), Conflicts: []model.Conflict{}}
		var mine model.Mode
		var split *model.SRIOVConfig
		if k := cfg.Cards[g.BDF]; k != nil && k.Matches(g) {
			mine, split = k.Mode, k.SRIOV
		}
		b.Profiles = m.profiles(g, split)
		if info.Problem == "" {
			for _, c := range m.conflicts(g, mine) {
				c.Splits, c.Harmless = c.makes == model.ModeSRIOV, len(c.breaks) == 0
				b.Conflicts = append(b.Conflicts, c.Conflict)
			}
		}
		st.Cards = append(st.Cards, b)
	}
	return st
}
