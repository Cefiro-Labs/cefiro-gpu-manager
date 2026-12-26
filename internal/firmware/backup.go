package firmware

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/fetch"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
)

// region is a part of the card's flash memory, as the kernel publishes it.
type region struct {
	dev  string // "/dev/mtd0ro"
	name string // "GSC"
	size int64
}

var reMTD = regexp.MustCompile(`^mtd(\d+): ([0-9a-f]+) [0-9a-f]+ "xe\.nvm\.(\d+)\.([A-Za-z0-9_]+)"$`)

// regions finds the memory of a card in /proc/mtd. Only the read-only node of
// each region is ever used: nothing in this program may write to them.
func (m *Manager) regions(bdf string) []region {
	if !pci.IsBDF(bdf) {
		return nil
	}
	n := func(s string) int { v, _ := strconv.ParseInt(s, 16, 32); return int(v) }
	id := strconv.Itoa(n(bdf[:4])<<16 | n(bdf[5:7])<<8 | n(bdf[8:10])<<3 | n(bdf[11:]))
	s, _ := host.ReadString(m.h, "/proc/mtd")
	var out []region
	for l := range strings.Lines(s) {
		if f := reMTD.FindStringSubmatch(strings.TrimSpace(l)); f != nil && f[3] == id {
			size, _ := strconv.ParseInt(f[2], 16, 64)
			out = append(out, region{"/dev/mtd" + f[1] + "ro", f[4], size})
		}
	}
	return out
}

var reOdd = regexp.MustCompile(`[^a-z0-9]+`)

func backupPrefix(bdf string) string { return strings.ReplaceAll(bdf, ":", "-") + "_" }

// Backups lists the copies kept, newest first, as file names. Those of a card that was
// in the same slot before are there too, and the name tells its model.
func (m *Manager) Backups(bdf string) []string {
	out := []string{}
	files, _ := os.ReadDir(filepath.Join(m.dir, "backups"))
	for _, f := range files {
		if strings.HasPrefix(f.Name(), backupPrefix(bdf)) && strings.HasSuffix(f.Name(), ".zip") {
			out = append(out, f.Name())
		}
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out
}

// copies counts the ones taken from this card: there may have been another in its slot.
func (m *Manager) copies(g *model.GPU) (n int) {
	for _, name := range m.Backups(g.BDF) {
		if m.takenFrom(name) == identity(g) {
			n++
		}
	}
	return n
}

// takenFrom is the identity of the card that a copy was taken from, "" when it does not
// say. It is read once: a copy does not change.
func (m *Manager) takenFrom(name string) string {
	m.mu.Lock()
	id := m.taken[name]
	m.mu.Unlock()
	if id != "" {
		return id
	}
	z, err := zip.OpenReader(filepath.Join(m.dir, "backups", name))
	if err != nil {
		return ""
	}
	defer z.Close()
	f, err := z.Open("card.json")
	if err != nil {
		return ""
	}
	defer f.Close()
	var card struct{ ID string }
	if json.NewDecoder(f).Decode(&card) != nil {
		return ""
	}
	m.mu.Lock()
	m.taken[name] = card.ID
	m.mu.Unlock()
	return card.ID
}

// Backup is the path of a copy, "" when there is no such copy.
func (m *Manager) Backup(bdf, name string) string {
	if !slices.Contains(m.Backups(bdf), name) {
		return ""
	}
	return filepath.Join(m.dir, "backups", name)
}

// PlanBackup copies the card's flash memory, read-only, into the app's data.
func (m *Manager) PlanBackup(ctx context.Context, g *model.GPU) (*plan.Plan, error) {
	regions := m.regions(g.BDF)
	name := strings.Trim(reOdd.ReplaceAllString(strings.ToLower(g.Model), "-"), "-")
	file := filepath.Join(m.dir, "backups", backupPrefix(g.BDF)+time.Now().Format("20060102-150405")+"-"+rand.Text()+"_"+name+".zip")
	p := &plan.Plan{Kind: "firmware.backup", GPU: g.BDF, Local: true, Risk: plan.RiskSafe,
		Title: i18n.F("Copiar la memoria de firmware de la %[1]s", "Copy the firmware memory of the %[1]s", g.Model),
		Summary: i18n.T("Lee el chip de memoria de la tarjeta y guarda la copia en los datos de Cefiro. A la tarjeta no se le escribe nada.",
			"It reads the card's memory chip and keeps the copy in Cefiro's data. Nothing is written to the card.")}
	p.Notice(plan.Notice{Code: "not-restorable", Level: plan.Info,
		Title: i18n.T("Esta copia es para un taller, no para deshacer", "This copy is for a repair shop, not for undoing"),
		Body:  i18n.T("Cefiro no puede restaurarla: haría falta un programador conectado al chip. Guárdala por si un día la tarjeta no arranca y alguien la repara, o te la pide el soporte.", "Cefiro cannot restore it: that takes a programmer connected to the chip. Keep it in case one day the card does not start and someone repairs it, or support asks for it.")})
	p.Notice(plan.Notice{Code: "private", Level: plan.Info,
		Title: i18n.T("No la publiques", "Do not publish it"),
		Body:  i18n.T("Puede llevar datos que identifican tu tarjeta, como el número de serie.", "It may carry data that identifies your card, such as the serial number.")})
	if len(regions) == 0 {
		p.Block("no-mtd", i18n.T("Este kernel no deja leer la memoria de la tarjeta", "This kernel does not let the card's memory be read"),
			i18n.T("No aparece en /proc/mtd. Hace falta que el driver xe lleve la tarjeta y que el kernel traiga el módulo mtd_intel_dg.", "It is not in /proc/mtd. The xe driver must run the card and the kernel must include the mtd_intel_dg module."),
			i18n.T("Prueba «modprobe mtd_intel_dg». Si no existe, tu distribución no lo incluye: puedes actualizar el firmware igualmente, solo que sin copia.", "Try \"modprobe mtd_intel_dg\". If it does not exist, your distribution does not include it: you can update the firmware all the same, only without a copy."))
		return p, nil
	}
	s := plan.Step{Title: i18n.F("Leer %[1]d zonas de memoria y guardarlas en un .zip con sus huellas SHA-256", "Read %[1]d memory regions and keep them in a .zip with their SHA-256 hashes", len(regions))}
	var total int64
	for _, r := range regions {
		total += r.size
		s.Commands = append(s.Commands, "cat "+r.dev+" > "+r.name+".bin")
	}
	s.Commands = append(s.Commands, "sha256sum *.bin > SHA256SUMS", "zip "+host.Quote(file)+" *.bin SHA256SUMS card.json")
	if m.free() < total+fetch.Reserve {
		p.Block("disk", i18n.T("No hay sitio en el disco", "Not enough disk space"), i18n.FromError(fetch.ErrDisk), i18n.Text{})
	}
	p.Changes = []plan.Change{{Label: i18n.T("Copia de la memoria", "Copy of the memory"), Before: i18n.F("%[1]d guardadas", "%[1]d kept", m.copies(g)), After: i18n.Same(filepath.Base(file)), Effect: plan.Gain, Note: i18n.Same(size(total))}}
	s.Run = func(e *plan.Exec) error { return m.backup(e, g, regions, file) }
	p.Add(s)
	return p, nil
}

func (m *Manager) backup(e *plan.Exec, g *model.GPU, regions []region, file string) error {
	// While it is being written, the memory holds a mixture. A write that comes now
	// waits for the copy.
	ses := m.session(g.BDF)
	ses.copying.Lock()
	defer ses.copying.Unlock()
	mixed := i18n.Err("Se está escribiendo el firmware de esta tarjeta, así que la copia saldría a medias. Hazla cuando termine.", "This card's firmware is being written, so the copy would be a mixture. Make it when that ends.")
	foreign := func() error {
		// Flashing stops looking for the igsc of somebody else once it has seen none.
		if m.otherWrite(pci.MEI(e.Host, g.BDF)) {
			return mixed
		}
		if card, _ := holders(e.Host, pci.Read(e.Host, g.BDF)); slices.ContainsFunc(card, isFwupd) {
			return i18n.Err(
				"fwupd está usando la tarjeta %[1]s y puede estar actualizándola, así que la copia podría salir a medias y no se guarda. Espera a que termine y hazla entonces. "+stopIt.ES,
				"fwupd is using the card at %[1]s and may be updating it, so the copy could be a mixture and is not kept. Wait for it to finish and make it then. "+stopIt.EN, g.BDF)
		}
		if fwupdInhibiting(e.Host) {
			return &i18n.Error{Text: i18n.T(
				"fwupd tiene una actualización en marcha y puede estar escribiendo la tarjeta, así que la copia podría salir a medias y no se guarda. Espera a que termine y hazla entonces. "+stopIt.ES,
				"fwupd has an update in progress and may be writing the card, so the copy could be a mixture and is not kept. Wait for it to finish and make it then. "+stopIt.EN)}
		}
		return nil
	}
	if m.Flashing(g.BDF) {
		return mixed
	}
	if err := foreign(); err != nil {
		return err
	}
	var out, sums bytes.Buffer
	z := zip.NewWriter(&out)
	put := func(name string, data []byte) error {
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()})
		if err == nil {
			_, err = w.Write(data)
		}
		return err
	}
	for i, r := range regions {
		if err := e.Ctx.Err(); err != nil {
			return err
		}
		data, err := e.Host.ReadFile(r.dev)
		if errors.Is(err, fs.ErrNotExist) {
			return i18n.Err("El kernel anuncia %[1]s pero no existe. En Docker, el contenedor tiene que ver el /dev del equipo.", "The kernel announces %[1]s but it does not exist. In Docker, the container must see the machine's /dev.", r.dev)
		}
		if err != nil {
			return i18n.Because("No se ha podido leer "+r.dev, "Could not read "+r.dev, err)
		}
		if int64(len(data)) != r.size {
			return i18n.Err("De %[1]s se han leído %[2]d bytes y debían ser %[3]d. No se guarda una copia incompleta.", "%[2]d bytes were read from %[1]s and there should be %[3]d. An incomplete copy is not kept.", r.dev, len(data), r.size)
		}
		// A card that is not answering reads as all ones.
		if len(bytes.Trim(data, "\xff")) == 0 && r.name == "DESCRIPTOR" {
			return i18n.Err("La memoria de la tarjeta se lee vacía, así que la copia no serviría. Prueba con la tarjeta despierta, por ejemplo tras reiniciar.", "The card's memory reads as empty, so the copy would be useless. Try with the card awake, for example after a restart.")
		}
		fmt.Fprintf(&sums, "%x  %s.bin\n", sha256.Sum256(data), r.name)
		if err := put(r.name+".bin", data); err != nil {
			return err
		}
		e.Log("%s: %d bytes", r.name, len(data))
		e.Progress(float64(i+1) / float64(len(regions)+1))
	}
	if err := foreign(); err != nil { // it may have begun meanwhile
		return err
	}
	about := map[string]any{"model": g.Model, "board": g.Board, "id": identity(g), "address": g.BDF, "date": time.Now().UTC().Format(time.RFC3339)}
	if last := m.session(g.BDF).last.Load(); last != nil {
		about["versions"] = last.list()
	}
	b, err := json.MarshalIndent(about, "", "  ")
	if err != nil {
		return err
	}
	if err := errors.Join(put("SHA256SUMS", sums.Bytes()), put("card.json", b), z.Close()); err != nil {
		return err
	}
	if err := publish(file, out.Bytes(), os.Link); err != nil {
		return err
	}
	e.Log("kept in %s", file)
	return nil
}
