// Package config keeps what the person asked for: how each card should start, be
// split and be tuned. It lives in the app's data directory and, once the boot
// service is installed, on the host too. From then on that copy is the one that
// counts, because it is what the machine will do at the next boot.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/model"
)

// Version of the file format.
const Version = 1

// Config is the whole file.
type Config struct {
	Version  int              `json:"version"`
	Cards    map[string]*Card `json:"cards"` // by PCI address
	Settings Settings         `json:"settings"`
}

// Card is the configuration of one card. The ids guard against PCI addresses
// moving after a hardware or BIOS change: a card that does not match is skipped.
type Card struct {
	Device    string `json:"device"`
	SubVendor string `json:"subVendor"`
	SubDevice string `json:"subDevice"`

	// Mode is "" until the person chooses one: the app then leaves boot alone.
	Mode   model.Mode          `json:"mode,omitempty"`
	SRIOV  *model.SRIOVConfig  `json:"sriov,omitempty"`
	Tuning *model.TuningConfig `json:"tuning,omitempty"`
	// BootPower is the power limit in W that the card had before the app lowered it.
	// Kernels before 7.5 do not tell it once it is lower.
	BootPower float64 `json:"bootPowerW,omitempty"`
	// Staged is the boot during which the split was chosen for the next one: until the
	// machine restarts, nobody expects to see it.
	Staged string `json:"stagedBoot,omitempty"`

	// UnlockFWData allows replacing FWDATA. It is locked by default.
	UnlockFWData bool `json:"unlockFwData,omitempty"`
	// FWDataSHA is the FWDATA image the app itself wrote last, with the version it
	// had: two different images may share a version.
	FWDataSHA     string `json:"fwDataSha,omitempty"`
	FWDataVersion string `json:"fwDataVersion,omitempty"`
	// Written are components flashed but not started yet.
	Written []Written `json:"written,omitempty"`
	// Seen is what the card looked like last time, to notice changes made by
	// others (fwupd, a driver installed inside a VM).
	Seen *Seen `json:"seen,omitempty"`
}

// Written is a component waiting for a restart.
type Written struct {
	Component model.Component `json:"component"`
	Version   string          `json:"version"`
	VFs       int             `json:"vfs,omitempty"` // FWDATA only
	Needs     string          `json:"needs"`         // plan.Reboot or plan.ColdBoot
	BootID    string          `json:"bootId"`
	At        time.Time       `json:"at"`
}

// Seen is a snapshot of a card's firmware.
type Seen struct {
	TotalVFs int            `json:"totalVfs"`
	Parts    []model.FWPart `json:"parts"`
	At       time.Time      `json:"at"`
}

// Settings of the app.
type Settings struct {
	// Polling: "adaptive" (default) stops reading a card that is idle, so that it
	// can reach its low power states; "always"; "viewers" only while someone looks.
	Polling string `json:"polling"`
	// AlertTempC warns when the GPU gets hotter. 0 disables it.
	AlertTempC int `json:"alertTempC"`
	// Downloads is what Cefiro brings by itself, one of downloads.Modes. "" until the
	// person chooses.
	Downloads string `json:"downloads,omitempty"`
	// IntelNews is for looking at what Intel publishes too.
	IntelNews bool `json:"intelNews,omitempty"`
}

// Defaults for a new installation.
func Defaults() *Config {
	return &Config{Version: Version, Cards: map[string]*Card{}, Settings: Settings{Polling: "adaptive", AlertTempC: 90}}
}

// Decisions marks some of those made about a card. They are all that the boot
// service looks at; the rest of a Card are notes of the app.
type Decisions struct {
	Mode   bool `json:"mode,omitempty"`
	SRIOV  bool `json:"sriov,omitempty"`
	Tuning bool `json:"tuning,omitempty"`
}

// Host reaches the copy of the configuration that the boot service applies.
type Host struct {
	// Load returns nil without an error when there is no boot service. ask is for not
	// counting on where it was last time.
	Load func(ask bool) (*Config, error)
	// Save replaces what was loaded. It is nil when nothing may be written there.
	Save func(*Config) error
}

// Store is the open configuration. While the host has a copy, the store takes every
// decision from it before anything else: this data directory may be older, or new.
type Store struct {
	// Host is set right after opening the store, or never.
	Host Host

	path string
	// saving is held during a whole save, with the copy of the host.
	saving sync.Mutex
	fresh  bool // there is no file yet

	mu  sync.Mutex
	cfg *Config
	// owed are the decisions made here that have not reached the host yet. Until they
	// do, they are worth more than its copy.
	owed map[string]Decisions
}

// file is what is on disk: the configuration and what the host still has to learn.
type file struct {
	*Config
	Owed map[string]Decisions `json:"owed,omitempty"`
}

// Open reads the file, or starts from the defaults when there is none. A file
// that cannot be understood is an error: overwriting it would lose data.
func Open(dir string) (*Store, error) {
	s := &Store{path: filepath.Join(dir, "config.json")}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		s.cfg, s.fresh = Defaults(), true
		return s, nil
	}
	if err != nil {
		return s, err
	}
	var f file
	if s.cfg, err = Parse(b); err == nil {
		err = json.Unmarshal(b, &f)
	}
	s.owed = f.Owed
	return s, err
}

// Load reads a configuration file.
func Load(p string) (*Config, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse decodes a configuration.
func Parse(b []byte) (*Config, error) {
	c := Defaults()
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("the configuration cannot be read: %w", err)
	}
	if c.Version > Version {
		return nil, fmt.Errorf("the configuration was written by a newer version (format %d)", c.Version)
	}
	if c.Cards == nil {
		c.Cards = map[string]*Card{}
	}
	for k, v := range c.Cards {
		if v == nil {
			delete(c.Cards, k)
		}
	}
	return c, nil
}

// Get returns a copy, free to modify.
func (s *Store) Get() *Config { s.mu.Lock(); defer s.mu.Unlock(); return s.cfg.clone() }

// Card returns a copy of a card's configuration, never nil. The configuration of
// a different card that used to be at that address is not returned.
func (s *Store) Card(g *model.GPU) *Card { return s.Get().Card(g) }

// Card is the configuration of a card, as in Store.Card.
func (c *Config) Card(g *model.GPU) *Card {
	if k := c.Cards[g.BDF]; k != nil && k.Matches(g) {
		return k
	}
	return ForGPU(g)
}

// ForGPU starts an empty configuration for a card.
func ForGPU(g *model.GPU) *Card {
	return &Card{Device: g.Device, SubVendor: g.SubVendor, SubDevice: g.SubDevice}
}

// Matches reports whether the configuration was made for this very model.
func (c *Card) Matches(g *model.GPU) bool {
	return c.Device == g.Device && c.SubVendor == g.SubVendor && c.SubDevice == g.SubDevice
}

// Saver changes the configuration of one card and saves it. Packages that build
// plans receive one, to call it from Plan.OnSuccess.
type Saver func(func(*Card)) error

// Saver returns the one of a card.
func (s *Store) Saver(g *model.GPU) Saver {
	return func(f func(*Card)) error { return s.UpdateCard(g, f) }
}

// Pending reports decisions saved locally that the boot service has yet to receive.
func (s *Store) Pending(bdf string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.owed[bdf] != (Decisions{})
}

// UpdateCard changes the configuration of a card and saves.
func (s *Store) UpdateCard(g *model.GPU, f func(*Card)) error {
	return s.Update(func(c *Config) error {
		card := c.Cards[g.BDF]
		if card == nil || !card.Matches(g) {
			card = ForGPU(g)
			c.Cards[g.BDF] = card
		}
		f(card)
		return nil
	})
}

// Update changes the configuration and saves it: here first, and then on the host.
// Nothing changes on error. A copy that cannot be written is not one: what was
// decided stays noted as owed, also on disk, and goes with the next save.
func (s *Store) Update(f func(*Config) error) error { return s.update(false, f) }

func (s *Store) update(ask bool, f func(*Config) error) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	there, noService := s.load(ask)
	next, owed := s.Get(), map[string]Decisions{}
	maps.Copy(owed, s.owed)
	if there != nil {
		next.follow(there, owed)
		if s.fresh {
			next.Settings = there.Settings
		}
	}
	was := next.clone()
	if err := f(next); err != nil {
		return err
	}
	for _, bdf := range addresses(was, next) {
		if d, o := next.Cards[bdf].decided(was.Cards[bdf]), owed[bdf]; d != (Decisions{}) {
			owed[bdf] = Decisions{d.Mode || o.Mode, d.SRIOV || o.SRIOV, d.Tuning || o.Tuning}
		}
	}
	if noService {
		clear(owed)
	}
	if err := s.write(next, owed); err != nil {
		return err
	}
	// Notes alone are no reason to replace a copy that could not be understood.
	if s.Host.Save == nil || len(owed) == 0 && (there == nil || bytes.Equal(next.JSON(), was.JSON())) {
		return nil
	}
	if err := s.Host.Save(next.clone()); err != nil {
		log.Printf("The configuration has not reached the boot service, and it will be tried again: %[1]v / "+
			"La configuración no ha llegado al servicio de arranque, y se volverá a intentar: %[1]v", err)
		return nil
	}
	_ = s.write(next, nil) // if it fails, the same is copied again
	return nil
}

// load reads the copy of the host. Without one that can be understood the store goes
// on by itself.
func (s *Store) load(ask bool) (there *Config, noService bool) {
	if s.Host.Load == nil {
		return nil, true
	}
	there, err := s.Host.Load(ask)
	if err != nil {
		log.Printf("The configuration of the boot service cannot be read, so the one saved here is used: %[1]v / "+
			"No se puede leer la configuración del servicio de arranque, así que se usa la guardada aquí: %[1]v", err)
	}
	return there, there == nil && err == nil
}

// write leaves a configuration on disk, if it is not the one that is there, and in use.
func (s *Store) write(c *Config, owed map[string]Decisions) error {
	b := encode(file{c, owed})
	if !bytes.Equal(b, encode(file{s.Get(), s.owed})) {
		if err := writeAtomic(s.path, b); err != nil {
			return err
		}
		s.fresh = false
	}
	s.mu.Lock()
	s.cfg, s.owed = c, owed
	s.mu.Unlock()
	return nil
}

func writeAtomic(file string, b []byte) error {
	dir := filepath.Dir(file)
	name := file + ".tmp"
	tmp, err := os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, file); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// Follow brings the store up to date with the copy of the host, and the copy with
// what is owed to it. It tells which cards have other decisions now.
func (s *Store) Follow() (cards []string, err error) {
	was := s.Get()
	err = s.update(true, func(*Config) error { return nil })
	now := s.Get()
	for _, bdf := range addresses(was, now) {
		if now.Cards[bdf].decided(was.Cards[bdf]) != (Decisions{}) {
			cards = append(cards, bdf)
		}
	}
	return cards, err
}

// Follows reports whether the store agrees with a copy of the host.
func (s *Store) Follows(there *Config) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cfg.clone()
	c.follow(there.clone(), s.owed)
	return bytes.Equal(c.JSON(), s.cfg.JSON())
}

// follow takes from the copy of the host what it decides about each card, also when
// that is nothing, except what is owed to it. The notes about a card stay, unless it
// was not known here or is another one: then they come from there. The permission to
// change FWDATA never does, because it was given in another installation.
func (c *Config) follow(there *Config, owed map[string]Decisions) {
	for _, bdf := range addresses(c, there) {
		mine, theirs, but := c.Cards[bdf], there.Cards[bdf], owed[bdf]
		if theirs != nil && (mine == nil || !mine.sameModel(theirs)) {
			if but == (Decisions{}) { // otherwise it was forgotten or replaced here
				theirs.UnlockFWData = false
				c.Cards[bdf] = theirs
			}
			continue
		}
		if theirs == nil {
			theirs = &Card{}
		}
		if !but.Mode {
			mine.Mode = theirs.Mode
		}
		if !but.SRIOV {
			mine.SRIOV = theirs.SRIOV
		}
		if !but.Tuning {
			if mine.Tuning = theirs.Tuning; theirs.BootPower > 0 {
				mine.BootPower = theirs.BootPower // it goes with them
			}
		}
	}
}

// addresses are those of every card in some configurations, in order.
func addresses(cs ...*Config) []string {
	all := map[string]bool{}
	for _, c := range cs {
		for bdf := range c.Cards {
			all[bdf] = true
		}
	}
	return slices.Sorted(maps.Keys(all))
}

// decided tells which decisions are not the ones that a card had. Those about
// another model are other decisions, although they read the same.
func (c *Card) decided(was *Card) Decisions {
	if c == nil {
		c = &Card{}
	}
	if was == nil {
		was = &Card{}
	} else if c.Device != "" && !c.sameModel(was) && was.decided(nil) != (Decisions{}) {
		return Decisions{true, true, true}
	}
	same := func(a, b any) bool { return bytes.Equal(encode(a), encode(b)) }
	return Decisions{c.Mode != was.Mode, !same(c.SRIOV, was.SRIOV), !same(c.Tuning, was.Tuning)}
}

func (c *Card) sameModel(o *Card) bool {
	return c.Device == o.Device && c.SubVendor == o.SubVendor && c.SubDevice == o.SubDevice
}

// JSON encodes the configuration as it is saved.
func (c *Config) JSON() []byte { return encode(c) }

func encode(v any) []byte {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err) // plain data: cannot happen
	}
	return append(b, '\n')
}

func (c *Config) clone() *Config {
	n, err := Parse(c.JSON())
	if err != nil {
		panic(err)
	}
	return n
}
