package boot

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/platform"
)

// Copy is the way of the store to the configuration that the boot service of this
// host applies.
func Copy(h host.Host, self Self) config.Host {
	c := &hostCopy{h: h, self: self}
	if h.Info().ReadOnly {
		return config.Host{Load: c.load}
	}
	return config.Host{Load: c.load, Save: c.save}
}

// hostCopy is used by one save at a time.
type hostCopy struct {
	h     host.Host
	self  Self
	known string // the folder of the service, last time
	file  string // the one that has just been read, "" when that was not possible
	was   string // what was in it
}

func (c *hostCopy) load(ask bool) (*config.Config, error) {
	c.file = ""
	dir, err := c.find(ask)
	if err != nil || dir == "" {
		return nil, err
	}
	c.known = dir
	b, err := c.h.ReadFile(dir + "/" + configName)
	if err != nil {
		return nil, err
	}
	c.file, c.was = dir+"/"+configName, string(b)
	return config.Parse(b)
}

// save replaces what was read, if it is still there: another Cefiro, or a plan of this
// one, may have written since then. Only the plan that installs the service makes the
// file.
func (c *hostCopy) save(cfg *config.Config) error {
	if c.file == "" {
		return errors.New("its copy could not be read")
	}
	now := string(cfg.JSON())
	switch old, err := c.h.ReadFile(c.file); {
	case err != nil:
		return err
	case string(old) != c.was:
		return errors.New("its copy has just changed")
	case c.was == now:
		return nil
	}
	return c.h.WriteFile(c.file, []byte(now), 0o644)
}

// find tells in which folder the service keeps its files, "" when there is none.
func (c *hostCopy) find(ask bool) (string, error) {
	if p := c.h.Info().Problem; p != "" {
		return "", fmt.Errorf("the host cannot be reached (%s)", p)
	}
	kind, _ := platform.Detect(c.h)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m := &machine{ctx: ctx, h: c.h, info: model.HostInfo{Platform: kind}}
	if kind == model.TrueNAS {
		// Its middleware knows, but it is slow, and a save may be the note of a firmware
		// that has just been written. Our own plans never move it out of this folder.
		if ours, _, _ := m.place(c.self); !ask && c.known != "" && c.known == ours && c.h.Exists(ours+"/"+configName) {
			return ours, nil
		}
		if m.readScript(); m.nas.err != nil {
			return "", m.nas.err
		}
	}
	m.readService()
	if m.svc.installed && m.svc.dir == "" {
		return "", errors.New("the init script of TrueNAS is not the one that Cefiro writes")
	}
	if !m.svc.installed {
		return "", nil
	}
	return m.svc.dir, nil
}
