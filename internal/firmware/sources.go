package firmware

import (
	"cmp"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/fetch"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/origin"
	"cefiro-gpu-manager/internal/plan"
)

// source is a package published by Intel. The addresses are fixed: Intel's do not
// follow from the version, and its download pages reject automatic clients.
type source struct {
	model.Source
	url    string
	sum    string // SHA-256 of the file
	signed string // or what Intel's signature says of it
	exact  bool   // Bytes is exact
	tag    string // how the catalogue's sources name it
	taken  bool   // of a late one: its images are known by now
}

const lvfs = "https://fwupd.org/downloads/"

// published is when each package was offered to everybody: on LVFS, the day it was
// signed there; for a driver, the date Intel's download page gives.
var published = map[string]string{
	"LVFS 21.1174": "2025-12-19", "LVFS 21.1177": "2026-02-23", "LVFS 21.1180": "2026-06-11",
	"driver 6979": "2025-09-03", "driver 8306": "2025-12-23", "driver 8314": "2026-02-11", "driver 8515": "2026-03-25",
	"driver 8517": "2026-04-24", "driver 8804": "2026-06-30", "driver 8805": "2026-07-16", "driver 8864": "2026-07-20",
	"driver 8976": "2026-09-25", "driver 8991": "2026-08-25", "driver 9033": "2026-09-29", "driver 9175": "2026-11-04",
	"driver 9261": "2026-12-11",
}

var sources = []source{
	{Source: model.Source{ID: "lvfs-21.1180", Name: "LVFS 21.1180", Bytes: 17145228,
		Notes: i18n.T("La descarga ligera, con lo último: FW code 21.1182 (31.1062 para B65, B65 Super y B70) y OPROM 23.1066. Sus FWDATA son las públicas: en una B50 dejan 2 particiones.",
			"The light download, with the latest: FW code 21.1182 (31.1062 for B65, B65 Super and B70) and OPROM 23.1066. Its FWDATA images are the public ones: on a B50 they leave 2 partitions.")},
		url: lvfs + "a4dedea0bb88dd9f0cb9260dc7c065fda60d926c739c2ef5f007ecaf1e6d5637-intel-arc-bmg-21.1180.cab", sum: "a4dedea0bb88dd9f0cb9260dc7c065fda60d926c739c2ef5f007ecaf1e6d5637", exact: true, tag: "LVFS 21.1180"},
	{Source: model.Source{ID: "lvfs-21.1177", Name: "LVFS 21.1177", Bytes: 14113882,
		Notes: i18n.T("La entrega anterior. Es la única con las últimas FWDATA de la B570 y de la B60 de referencia de Intel, y trae la 203.39 de la B50.",
			"The previous release. The only one with the latest FWDATA for the B570 and Intel's reference B60, and it has 203.39 for the B50.")},
		url: lvfs + "e7a26f6a3fdffc4c052de2fce41759aa4ecef93822f57d2156f3bc999ce111af-intel-arc-bmg-21.1177.cab", sum: "e7a26f6a3fdffc4c052de2fce41759aa4ecef93822f57d2156f3bc999ce111af", exact: true, tag: "LVFS 21.1177"},
	{Source: model.Source{ID: "lvfs-21.1174", Name: "LVFS 21.1174", Bytes: 9210831,
		Notes: i18n.T("La primera entrega. Solo interesa para volver a una FWDATA de entonces.",
			"The first release. Only useful to go back to an FWDATA of that time.")},
		url: lvfs + "323e61b9ae9c64b1430d92bca80c7d9fbad3c50f56817553337152feadc4792a-intel-arc-bmg-21.1174.cab", sum: "323e61b9ae9c64b1430d92bca80c7d9fbad3c50f56817553337152feadc4792a", exact: true, tag: "LVFS 21.1174"},
	{Source: model.Source{ID: "intel-8804", Name: "Intel driver 101.8804", Bytes: 808259976, Golden: true,
		Notes: i18n.T("Driver de Windows de Intel, del que solo se guarda el firmware (unos 15 MB). Es la descarga más pequeña con la FWDATA de 24 particiones de la B50, que no está en LVFS.",
			"Intel's Windows driver, of which only the firmware is kept (some 15 MB). It is the smallest download with the 24 partition FWDATA for the B50, which is not on LVFS.")},
		url: "https://downloadmirror.intel.com/922892/gfx_win_101.8804.exe", sum: "6797e88ac8aa6b66fc87078fcd695c03e9fa127e38d4666439ae6082b56042fc", exact: true, tag: "driver 8804"},
	{Source: model.Source{ID: "intel-9261", Name: "Intel driver 101.9261", Bytes: 901207632, Golden: true,
		Notes: i18n.T("El driver de Windows más reciente que conocemos. Para B50, B60, B65, B65 Super y B70 no trae nada más nuevo que LVFS, salvo la FWDATA de la Maxsun B60 Dual, pero incluye las de 24 particiones de la B50 y de la B580.",
			"The most recent Windows driver we know of. For B50, B60, B65, B65 Super and B70 it has nothing newer than LVFS, except the FWDATA for the Maxsun B60 Dual, but it includes the 24 partition ones for the B50 and the B580.")},
		url: "https://downloadmirror.intel.com/934965/gfx_win_101.9261.exe", sum: "9159c0563512e5471a12aa0cc2b2c671840b176c69a6bcce1d91b3899dac5ca4", exact: true, tag: "driver 9261"},
	{Source: model.Source{ID: "intel-6979", Name: "Intel driver 101.6979", Bytes: 847841592,
		Notes: i18n.T("Driver antiguo de Windows. Es la única fuente conocida de la FWDATA 203.31 de la B50, la de 12 particiones. El resto de su firmware es viejo.",
			"An old Windows driver. The only known source of FWDATA 203.31 for the B50, the one with 12 partitions. The rest of its firmware is old.")},
		url: "https://downloadmirror.intel.com/861406/gfx_win_101.6979.exe", sum: "60b5e79c7372394e72714de1f20cc234e42045ea9cecb16746914bbd1a9e8ce9", exact: true, tag: "driver 6979"},
}

func (s *source) driver() bool { return strings.HasSuffix(s.url, ".exe") }

// file says how to download it, and from whom.
func (s *source) file() fetch.File {
	f := fetch.File{URL: s.url, From: origin.LVFSHost, Bytes: s.Bytes, Exact: s.exact, Sum: s.sum}
	if s.driver() {
		f.From = origin.IntelHost
	}
	return f
}

// expected lists the published images of a source, by SHA-256.
func (m *Manager) expected(s *source) []string {
	var out []string
	for _, e := range m.all() {
		if e.SHA256 != "" && s.has(e) {
			out = append(out, e.SHA256)
		}
	}
	return out
}

func (m *Manager) missing(s *source) int {
	n := 0
	for _, sha := range m.expected(s) {
		if m.item(sha) == nil {
			n++
		}
	}
	return n
}

// complete tells that nothing would come out of downloading a source.
func (m *Manager) complete(s *source) bool { return m.missing(s) == 0 && (!s.Late || s.taken) }

// Sources lists where firmware can be downloaded from.
func (m *Manager) Sources() []model.Source {
	out := []model.Source{}
	for _, s := range m.sources() {
		out = append(out, m.source(s))
	}
	return out
}

func (m *Manager) source(s *source) model.Source {
	out := s.Source
	out.Date, out.Have = cmp.Or(published[s.tag], s.Date), m.complete(s)
	out.Golden = out.Golden || slices.ContainsFunc(m.all(), func(e *entry) bool { return e.VFs == 24 && s.has(e) })
	return out
}

// PlanFetch downloads a source and adds its images. The plan is Local.
func (m *Manager) PlanFetch(id string) (*plan.Plan, error) { return m.planFetch(id, false) }

// PlanBring is the same when nobody has asked for it: the images that somebody deleted from
// the library do not come back with the others.
func (m *Manager) PlanBring(id string) (*plan.Plan, error) { return m.planFetch(id, true) }

func (m *Manager) planFetch(id string, alone bool) (*plan.Plan, error) {
	for _, s := range m.sources() {
		if s.ID == id {
			return m.fetch(s, alone), nil
		}
	}
	return nil, i18n.Err("No existe esa fuente de firmware.", "There is no such firmware source.")
}

func (m *Manager) fetch(s *source, alone bool) *plan.Plan {
	pkg := filepath.Join(m.tmpDir(), s.ID+filepath.Ext(s.url))
	p := &plan.Plan{
		Kind: "firmware.fetch", Local: true, Risk: plan.RiskSafe,
		Title: i18n.F("Descargar el firmware de %[1]s", "Download the firmware from %[1]s", s.Name),
		Summary: i18n.T("Solo se guarda en la biblioteca de Cefiro. A la tarjeta no se le escribe nada: eso lo eliges después.",
			"It is only kept in Cefiro's library. Nothing is written to the card: you choose that later."),
		Changes: []plan.Change{{Label: i18n.T("Descarga", "Download"), Before: i18n.Same("-"), After: i18n.Same(size(s.Bytes)), Effect: plan.Neutral, Note: s.Notes}},
	}
	if m.complete(s) {
		p.Notice(plan.Notice{Code: "have", Level: plan.Info,
			Title: i18n.T("Ya lo tienes todo", "You already have it all"),
			Body:  i18n.T("Las imágenes conocidas de este paquete ya están en la biblioteca.", "The known images of this package are already in the library.")})
	}
	need := s.Bytes + fetch.Reserve + 100<<20
	if m.free() < need {
		p.Block("disk", i18n.T("No hay sitio en el disco", "Not enough disk space"),
			i18n.F("Durante la descarga hacen falta unos %[1]s libres donde Cefiro guarda sus datos, y hay %[2]s.", "The download needs about %[1]s free where Cefiro keeps its data, and there are %[2]s.", size(need), size(m.free())),
			i18n.T("Libera espacio, o descarga el paquete en otro ordenador y sube solo los .bin.", "Free some space, or download the package on another computer and upload only the .bin files."))
	}
	if s.driver() {
		p.Notice(plan.Notice{Code: "large", Level: plan.Info,
			Title: i18n.T("Es una descarga grande", "It is a large download"),
			Body:  i18n.T("Desempaquetarlo usa unos 300 MB de memoria durante un minuto. El instalador se borra al terminar y no se ejecuta nunca.", "Unpacking it uses some 300 MB of memory for a minute. The installer is deleted at the end and is never run.")})
	}
	get := plan.Step{
		Title:    i18n.F("Descargar %[1]s", "Download %[1]s", s.Name),
		Commands: []string{"curl -fL -o " + host.Quote(pkg) + " " + host.Quote(s.url)},
		Run:      func(e *plan.Exec) error { return m.download(e, s, pkg) },
	}
	if s.sum != "" {
		get.Commands = append(get.Commands, "echo '"+s.sum+"  "+pkg+"' | sha256sum -c")
	}
	keep := plan.Step{Title: i18n.T("Guardar las imágenes de firmware en la biblioteca", "Keep the firmware images in the library")}
	if s.driver() {
		keep.Title = i18n.T("Sacar solo el firmware y guardarlo en la biblioteca", "Take only the firmware out and keep it in the library")
		keep.Commands = []string{unpackCmd(pkg, filepath.Join(m.tmpDir(), "driver")).String()}
	}
	keep.Run = func(e *plan.Exec) error {
		if alone {
			m.mu.Lock()
			unwanted := slices.Clone(m.found.Unwanted)
			m.mu.Unlock()
			defer func() { // also when only some of it could be kept
				for _, sha := range unwanted {
					if m.item(sha) == nil {
						continue
					}
					if err := m.Delete(sha); err != nil {
						e.Warn("%s: %v", sha, err)
						continue
					}
					e.Log("%s: somebody deleted it, so it is left out", sha)
				}
			}()
		}
		var got *haul
		var err error
		if s.driver() {
			got, err = m.importDriver(e.Ctx, pkg, func(ctx context.Context, c host.Cmd) (host.Result, error) {
				limited := *e
				limited.Ctx = ctx
				return limited.Command(c)
			})
		} else {
			var f *os.File
			if f, err = os.Open(pkg); err == nil {
				got, err = m.importFrom(e.Ctx, filepath.Base(pkg), f)
				f.Close()
			}
		}
		if err != nil {
			return err
		}
		for _, n := range got.odd {
			e.Warn("%s: this version of Cefiro does not understand it", n)
		}
		if s.Late {
			s := *s
			if s.Date, err = got.since(s.Date); err != nil {
				e.Warn("%v", err)
			}
			if err := m.learn(&s, got); err != nil {
				return err
			}
		}
		unknown := 0
		for _, i := range got.images {
			if !m.Knows(i.SHA256) {
				unknown++
				e.Warn("%s %s (%s): not in the catalogue, sha256 %s", i.Component, i.Version, i.File, i.SHA256)
			}
		}
		e.Log("%d images in the library, %d of them unknown to the catalogue", len(got.images), unknown)
		if n := m.missing(s); n > 0 {
			return i18n.Err("Al paquete le faltan %[1]d imágenes que debería traer: puede estar dañado. Lo que sí traía se ha guardado.",
				"The package lacks %[1]d images it should have: it may be damaged. What it did have was kept.", n)
		}
		return nil
	}
	p.Add(get, keep)
	p.Finally = func(*plan.Exec) { os.Remove(pkg) }
	return p
}

// download gets a package and checks whose it is.
func (m *Manager) download(e *plan.Exec, s *source, pkg string) error {
	if err := m.Client.Save(e.Ctx, s.file(), pkg, e); err != nil || s.signed == "" {
		return err
	}
	f, err := os.Open(pkg)
	if err != nil {
		return err
	}
	defer f.Close()
	i, err := f.Stat()
	if err != nil {
		return err
	}
	localRange := func(_ context.Context, off, n int64) ([]byte, error) {
		b := make([]byte, n)
		_, err := io.ReadFull(io.NewSectionReader(f, off, n), b)
		return b, err
	}
	sig, err := origin.ReadSignature(e.Ctx, i.Size(), localRange)
	if err != nil {
		return err
	}
	if err := sig.Check(f, i.Size()); err != nil {
		return err
	}
	if h := hex.EncodeToString(sig.Digest[:]); h != s.signed {
		return i18n.Err("El instalador descargado no es el que firmó Intel (la huella de su firma no es %[1]s). Se ha descartado.",
			"The downloaded installer is not the one Intel signed (the hash of its signature is not %[1]s). It was discarded.", s.signed)
	}
	e.Log("signed by Intel, authenticode sha256 %s: correct", s.signed)
	return nil
}

func size(n int64) string {
	if n >= 1e9 {
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	}
	return fmt.Sprintf("%.0f MB", float64(n)/1e6)
}
