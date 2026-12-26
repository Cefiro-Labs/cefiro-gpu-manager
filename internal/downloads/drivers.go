package downloads

import (
	"crypto/rand"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/doctor"
	"cefiro-gpu-manager/internal/fetch"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/origin"
	"cefiro-gpu-manager/internal/plan"
)

// DriverFetch is the kind of the plans that download a driver for the VMs.
const DriverFetch = "driver.fetch"

// windows is a driver of Intel for the Windows VMs, kept whole and as Intel publishes it.
type windows struct {
	id, name, url string
	bytes         int64
	sum           string
	devices       []string // the cards whose partitions it is offered for
	notes         i18n.Text
}

// The drivers do not follow what Intel publishes: a newer one is not a better one inside a
// partition, and only a new version of Cefiro changes this list.
var drivers = []windows{
	{id: "windows-8314", name: "101.8314", url: "https://downloadmirror.intel.com/874367/gfx_win_101.8314.exe", bytes: 810024768,
		sum: "ea438576b6058f1dc062f5dd20cd7f14ebd9365f14b9ff5feab15fd5246df70e", devices: []string{"e211", "e212"},
		notes: i18n.T("Con una partición, varios dueños cuentan que vuelven a esta cuando una más nueva da el error 43. A otros les funcionan las posteriores.",
			"With a partition, several owners report going back to this one when a newer one gives error 43. The later ones work for others.")},
	{id: "windows-8976", name: "101.8976", url: "https://downloadmirror.intel.com/929467/gfx_win_101.8976.exe", bytes: 896547608,
		sum:     "1985002c448981ec9e0e983134be5618102ff2b76c296b9205d01b9fb99ec769815a812d654504267fb443aa22ae434151761f5e90e5dae3f883a5ec0963f7db",
		devices: []string{"e222", "e223"},
		notes: i18n.T("La más nueva de la rama Pro que conoce esta versión de Cefiro. No sabemos de nadie que la haya confirmado con particiones de esta tarjeta.",
			"The newest of the Pro branch that this version of Cefiro knows. We know of nobody who has confirmed it with partitions of this card.")},
}

func (d *windows) file() string { return path.Base(d.url) }

func (w *Watcher) kept(d *windows) string { return filepath.Join(w.o.Dir, d.file()) }

// has tells whether a driver is here. It was checked before it got its name.
func (w *Watcher) has(d *windows) bool {
	i, err := os.Stat(w.kept(d))
	return err == nil && (i.Size() == d.bytes || w.o.Demo)
}

// Driver is one of them as it is shown.
type Driver struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	File  string    `json:"file"`
	Bytes int64     `json:"bytes"`
	Notes i18n.Text `json:"notes"`
	Have  bool      `json:"have"`
	// For are the VMs whose partition it suits.
	For  []string `json:"for"`
	Link *Link    `json:"link,omitempty"`
}

// Link lets a VM take a driver from here without the password of Cefiro.
type Link struct {
	Code  string    `json:"code"`
	Until time.Time `json:"until"`
}

const linkLife = 24 * time.Hour

func (w *Watcher) drivers(vms []doctor.WindowsVM) []Driver {
	out := []Driver{}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.offered {
		d := &w.offered[i]
		x := Driver{ID: d.id, Name: d.name, File: d.file(), Bytes: d.bytes, Notes: d.notes, Have: w.has(d), For: w.suits(d, vms)}
		if l := w.mem.Links[d.id]; l != nil && x.Have && time.Now().Before(l.Until) {
			x.Link = l
		}
		out = append(out, x)
	}
	return out
}

// suits lists the VMs with a partition of a card that a driver is offered for. Not those
// with a whole card: there Intel's installer updates the card's firmware without asking,
// and that can take partitions away.
func (w *Watcher) suits(d *windows, vms []doctor.WindowsVM) []string {
	names := []string{}
	for _, v := range vms {
		for _, g := range w.o.Cards() {
			if g.BDF == v.GPU && !v.Whole && slices.Contains(d.devices, g.Device) && !slices.Contains(names, v.Name) {
				names = append(names, v.Name)
			}
		}
	}
	return names
}

// wantedDrivers are the ones that some VM could use, and are not here.
func (w *Watcher) wantedDrivers(vms []doctor.WindowsVM) []wanted {
	var out []wanted
	dropped := w.memory().Dropped
	for i := range w.offered {
		d := &w.offered[i]
		if names := w.suits(d, vms); len(names) > 0 && !w.has(d) && !slices.Contains(dropped, d.id) {
			out = append(out, wanted{d, names})
		}
	}
	return out
}

type wanted struct {
	*windows
	vms []string
}

func (d wanted) item() Item {
	return Item{Kind: DriverFetch, ID: d.id, Name: "Intel driver " + d.name, Bytes: d.bytes, Notes: d.notes,
		Why: i18n.T("Es el driver de Windows para "+i18n.And(d.vms, " y ")+", que tiene una partición", "It is the Windows driver for "+i18n.And(d.vms, " and ")+", which has a partition")}
}

func (w *Watcher) find(id string) *windows {
	if i := slices.IndexFunc(w.offered, func(d windows) bool { return d.id == id }); i >= 0 {
		return &w.offered[i]
	}
	return nil
}

var errNoDriver = i18n.Err("Ese driver no está aquí.", "That driver is not here.")

// PlanDriver downloads a driver for the VMs. The plan is Local.
func (w *Watcher) PlanDriver(id string) (*plan.Plan, error) {
	d := w.find(id)
	if d == nil {
		return nil, errNoDriver
	}
	part := filepath.Join(w.tmp(), d.file())
	p := &plan.Plan{Kind: DriverFetch, Local: true, Risk: plan.RiskSafe,
		Title: i18n.F("Descargar el driver de Windows %[1]s", "Download the Windows driver %[1]s", d.name),
		Summary: i18n.T("Se guarda en Cefiro para pasarlo a tus VM. Cefiro no lo instala ni lo ejecuta.",
			"It is kept in Cefiro to hand it to your VMs. Cefiro does not install it or run it."),
		Changes: []plan.Change{{Label: i18n.T("Descarga", "Download"), Before: i18n.Same("-"), After: i18n.F("%d MB", "%d MB", d.bytes/1e6), Effect: plan.Neutral, Note: d.notes}},
	}
	if need := d.bytes + fetch.Reserve; fetch.Free(w.o.Dir) < need {
		p.Block("disk", i18n.T("No hay sitio en el disco", "Not enough disk space"),
			i18n.F("Hacen falta unos %[1]d MB libres donde Cefiro guarda sus datos, y hay %[2]d.", "It needs about %[1]d MB free where Cefiro keeps its data, and there are %[2]d.", need/1e6, fetch.Free(w.o.Dir)/1e6), i18n.Text{})
	}
	tool := "sha256sum"
	if len(d.sum) > 64 {
		tool = "sha512sum"
	}
	p.Add(plan.Step{
		Title:    i18n.F("Descargar %[1]s y comprobar su huella", "Download %[1]s and check its hash", d.file()),
		Commands: []string{"curl -fL -o " + host.Quote(w.kept(d)) + " " + d.url, "echo '" + d.sum + "  " + w.kept(d) + "' | " + tool + " -c"},
		Run: func(e *plan.Exec) error {
			if w.o.Demo {
				if err := os.WriteFile(part, []byte(pretended), 0600); err != nil {
					return err
				}
			} else if err := w.o.Client.Save(e.Ctx, fetch.File{URL: d.url, From: origin.IntelHost, Bytes: d.bytes, Exact: true, Sum: d.sum}, part, e); err != nil {
				return err
			}
			w.driversMu.Lock()
			defer w.driversMu.Unlock()
			if err := os.Rename(part, w.kept(d)); err != nil {
				return err
			}
			return w.edit(func(m *memory) {
				delete(m.Tries, d.id)
				m.Dropped = slices.DeleteFunc(m.Dropped, func(x string) bool { return x == d.id })
			})
		},
	})
	p.Finally = func(*plan.Exec) { os.Remove(part) }
	return p, nil
}

// Drop deletes a driver, which does not come back by itself.
func (w *Watcher) Drop(id string) error {
	w.driversMu.Lock()
	defer w.driversMu.Unlock()
	d := w.find(id)
	if d == nil || !w.has(d) {
		return errNoDriver
	}
	err := w.edit(func(m *memory) { // first, or it could come back
		delete(m.Links, id)
		if !slices.Contains(m.Dropped, id) {
			m.Dropped = append(m.Dropped, id)
		}
	})
	if err != nil {
		return err
	}
	return os.Remove(w.kept(d))
}

// Share makes a link to a driver, good for a day, or takes it back.
func (w *Watcher) Share(id string, yes bool) error {
	d := w.find(id)
	if d == nil || !w.has(d) {
		return errNoDriver
	}
	return w.edit(func(m *memory) {
		delete(m.Links, id)
		if yes {
			// Somebody may have to type it in the VM.
			m.Links[id] = &Link{Code: strings.ToLower(rand.Text()[:10]), Until: time.Now().Add(linkLife)}
		}
	})
}

// ServeHTTP gives a driver to whoever has its link: /d/CODE, or with the name of the file.
func (w *Watcher) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	code := strings.ToLower(r.PathValue("code"))
	l, d := w.linked(code)
	if d != nil && !time.Now().Before(l.Until) {
		d = nil
	}
	if d == nil {
		http.Error(out, "This link has expired or never existed. / Este enlace ha caducado o no existe.", http.StatusNotFound)
		return
	}
	f, err := os.Open(w.kept(d))
	if err != nil {
		http.Error(out, "The file is no longer here. / El archivo ya no está.", http.StatusNotFound)
		return
	}
	defer f.Close()
	i, err := f.Stat()
	if err != nil {
		http.Error(out, err.Error(), http.StatusInternalServerError)
		return
	}
	h := out.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", `attachment; filename="`+d.file()+`"`)
	h.Set("Cache-Control", "no-store")
	c := http.NewResponseController(out)
	defer c.SetWriteDeadline(time.Time{}) // the connection may go on with something else
	http.ServeContent(&giving{out, c, func() bool { _, d := w.linked(code); return d != nil }}, r, d.file(), i.ModTime(), f)
}

// linked finds the driver of a link, which may have expired.
func (w *Watcher) linked(code string) (*Link, *windows) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, l := range w.mem.Links {
		if l.Code == code {
			return l, w.find(id)
		}
	}
	return nil, nil
}

// giving ends a transfer when its link is taken back, or when whoever asked for it stops
// taking it. One that was under way when the link expired may finish.
type giving struct {
	http.ResponseWriter
	c     *http.ResponseController
	still func() bool
}

func (g *giving) Write(b []byte) (int, error) {
	if !g.still() {
		return 0, errNoDriver
	}
	g.c.SetWriteDeadline(time.Now().Add(2 * time.Minute))
	return g.ResponseWriter.Write(b)
}

const pretended = "This is the demo of Cefiro GPU Manager: there is no driver here.\r\n"

// pretend leaves the demo as if it had been looking for some time.
func (w *Watcher) pretend() error {
	d := &w.offered[0]
	if err := os.WriteFile(w.kept(d), []byte(pretended), 0o600); err != nil {
		return err
	}
	now := time.Now()
	w.mem.LVFS = look{Since: now.Add(-30 * 24 * time.Hour), Tried: now.Add(-3 * time.Hour), Good: now.Add(-3 * time.Hour), Next: now.Add(22 * time.Hour), Status: fine}
	return nil
}
