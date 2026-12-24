// Package firmware keeps a library of firmware images, tells what each one would
// change on a card, and writes them with igsc.
package firmware

import (
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/fetch"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

// Manager owns the library.
type Manager struct {
	h     host.Host
	dir   string
	store *config.Store
	// Client is what downloads.
	Client *fetch.Client

	// pause between questions to a card that is restarting, and patience in all.
	pause, patience time.Duration
	// quiet is how long fwupd must go without opening a card, once it was seen with one,
	// to believe that it has finished: it closes the card between two parts of an update.
	quiet time.Duration

	mu    sync.Mutex
	items map[string]*item  // library, by SHA-256
	extra map[string]*entry // images registered with Seed
	found findings          // what came out after this version
	cards map[string]*session
	notes map[string]note   // by PCI address
	taken map[string]string // the card each copy of a memory was taken from, by file name
	fwupd string            // its version, once asked
}

// session is what is remembered of a card between calls.
type session struct {
	// flashing is set while a write is under way: igsc must not be used for
	// anything else on that card.
	flashing atomic.Bool
	// alone is set once nobody else was seen writing on the card: an igsc left by an
	// earlier run of this program may still be at it.
	alone   atomic.Bool
	last    atomic.Pointer[reading]
	mu      sync.Mutex // serialises the readings
	wrote   time.Time  // when somebody else was last seen writing; under mu
	copying sync.Mutex // held while the card's memory is being copied
	asked   *answer    // the reading under way for Within; under the manager's mu
}

// New opens the library kept in dir (a directory of the app, not of the host).
func New(h host.Host, dir string, store *config.Store) (*Manager, error) {
	dir, err := filepath.Abs(dir) // igsc and 7zzs get these paths
	if err != nil {
		return nil, err
	}
	m := &Manager{
		h: h, dir: dir, store: store, Client: fetch.New("dev", nil), pause: 3 * time.Second, patience: 5 * time.Minute, quiet: 10 * time.Second,
		items: map[string]*item{}, extra: map[string]*entry{}, cards: map[string]*session{}, taken: map[string]string{},
	}
	return m, m.load()
}

// Flashing reports whether a card is being written now. Nothing else should talk
// to it meanwhile.
func (m *Manager) Flashing(bdf string) bool {
	s := m.session(bdf)
	switch {
	case s.flashing.Load():
		return true
	case s.alone.Load():
		return false
	}
	other := m.otherWrite(pci.MEI(m.h, bdf))
	s.alone.Store(!other)
	return other
}

// otherWrite looks for an igsc that this process did not start writing through a
// firmware channel.
func (m *Manager) otherWrite(mei string) bool {
	if mei == "" {
		return false
	}
	pids, _ := m.h.ReadDir("/proc")
	for _, pid := range pids {
		if pid[0] < '1' || pid[0] > '9' {
			continue
		}
		b, _ := m.h.ReadFile("/proc/" + pid + "/cmdline")
		args := strings.Split(string(b), "\x00")
		if path.Base(args[0]) != "igsc" || !slices.Contains(args, "update") {
			continue
		}
		if slices.Contains(args, mei) {
			return true
		}
		fds, _ := m.h.ReadDir("/proc/" + pid + "/fd") // without --device it takes the first card
		for _, fd := range fds {
			if t, _ := m.h.Readlink("/proc/" + pid + "/fd/" + fd); t == mei {
				return true
			}
		}
	}
	return false
}

func (m *Manager) session(bdf string) *session {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.cards[bdf]
	if s == nil {
		s = &session{}
		m.cards[bdf] = s
	}
	return s
}

// order in which the parts are listed and written. FWDATA goes last: everything
// else works with either the old or the new one.
var order = []model.Component{model.FWCode, model.OpromCode, model.OpromData, model.FWData}

func title(c model.Component) string {
	return map[model.Component]string{model.FWCode: "FW code", model.OpromCode: "OPROM code", model.OpromData: "OPROM data", model.FWData: "FWDATA"}[c]
}

// gloss says what a part is for, in one breath.
func gloss(c model.Component) i18n.Text {
	return map[model.Component]i18n.Text{
		model.FWCode:    i18n.T("el programa que gobierna la tarjeta: energía, ventilador, estabilidad", "the program that runs the card: power, fan, stability"),
		model.OpromCode: i18n.T("lo que da imagen antes de que arranque el sistema", "what gives a picture before the system starts"),
		model.OpromData: i18n.T("los ajustes de imagen de esta placa para el arranque", "this board's display settings for start-up"),
		model.FWData:    i18n.T("la configuración de la placa: cuántas particiones ofrece y qué límites de temperatura y consumo declara", "the board's configuration: how many partitions it offers and which temperature and power limits it declares"),
	}[c]
}
