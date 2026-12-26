package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/doctor"
	"cefiro-gpu-manager/internal/downloads"
	"cefiro-gpu-manager/internal/firmware"
	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sriov"
	"cefiro-gpu-manager/internal/tuning"
)

type errorBody struct {
	Error      i18n.Text `json:"error"`
	RetryAfter int       `json:"retryAfter,omitempty"`
}

var (
	textUnauthorized = i18n.T("Inicia sesión para continuar.", "Log in to continue.")
	errNoGPU         = i18n.Err("No encuentro esa tarjeta. ¿Se ha movido?", "That card cannot be found. Has it moved?")
	errBody          = i18n.Err("La petición no se entiende.", "The request cannot be understood.")
)

// handle adapts a function that returns a value or an error.
func handle(f func(r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := f(r)
		switch {
		case err != nil:
			reply(w, status(err), errorBody{Error: i18n.FromError(err)})
		case v == nil:
			w.WriteHeader(http.StatusNoContent)
		default:
			reply(w, http.StatusOK, v)
		}
	}
}

func status(err error) int {
	switch {
	case errors.Is(err, errNoGPU), errors.Is(err, plan.ErrUnknown):
		return http.StatusNotFound
	case errors.Is(err, plan.ErrBusy), errors.Is(err, plan.ErrStale), errors.Is(err, plan.ErrBlocked):
		return http.StatusConflict
	case errors.Is(err, plan.ErrLocked):
		return http.StatusForbidden
	case errors.Is(err, plan.ErrStopping):
		return http.StatusServiceUnavailable
	}
	return http.StatusBadRequest
}

func decode(r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil || d.Decode(new(any)) != io.EOF {
		return errBody
	}
	return nil
}

func (s *Server) routes(m *http.ServeMux) {
	card := func(f func(*http.Request, *model.GPU) (any, error)) http.HandlerFunc {
		return handle(func(r *http.Request) (any, error) {
			g := s.gpu(r.PathValue("bdf"))
			if g == nil {
				return nil, errNoGPU
			}
			return f(r, g)
		})
	}

	m.HandleFunc("POST /api/password", handle(s.postPassword))
	m.HandleFunc("GET /api/state", handle(func(*http.Request) (any, error) { return s.state.get(), nil }))
	m.HandleFunc("GET /api/events", s.getEvents)

	m.HandleFunc("GET /api/gpus/{bdf}/history", card(func(r *http.Request, g *model.GPU) (any, error) {
		n, err := strconv.Atoi(r.URL.Query().Get("minutes"))
		if err != nil || n < 1 || n > 7*24*60 {
			n = 15
		}
		return s.tele.History(g.BDF, time.Duration(n)*time.Minute), nil
	}))
	m.HandleFunc("GET /api/gpus/{bdf}/firmware", card(func(r *http.Request, g *model.GPU) (any, error) {
		return s.fw.State(r.Context(), g, r.URL.Query().Get("refresh") != ""), nil
	}))
	m.HandleFunc("POST /api/gpus/{bdf}/firmware/protect", card(func(r *http.Request, g *model.GPU) (any, error) {
		var b struct{ Protected *bool }
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		if b.Protected == nil {
			return nil, errBody
		}
		return nil, s.store.UpdateCard(g, func(c *config.Card) { c.UnlockFWData = !*b.Protected })
	}))
	m.HandleFunc("GET /api/gpus/{bdf}/tuning", card(func(r *http.Request, g *model.GPU) (any, error) {
		p := s.fw.State(r.Context(), g, false).Profile
		saved := s.store.Card(g)
		st := tuning.State(s.host, g, p, saved, s.hold)
		st.Guide = tuning.Guide(s.host, g, p, st, saved)
		return st, nil
	}))
	m.HandleFunc("GET /api/gpus/{bdf}/presets", card(func(_ *http.Request, g *model.GPU) (any, error) { return sriov.Presets(s.host, g), nil }))
	m.HandleFunc("GET /api/gpus/{bdf}/logs", card(func(r *http.Request, g *model.GPU) (any, error) {
		return s.readLogs(r, g, r.URL.Query().Get("rev"))
	}))
	m.HandleFunc("GET /api/gpus/{bdf}/logs/file", func(w http.ResponseWriter, r *http.Request) {
		g, err := s.gpu(r.PathValue("bdf")), error(errNoGPU)
		if g != nil {
			err = s.getLogFile(w, r, g)
		}
		if err != nil {
			reply(w, status(err), errorBody{Error: i18n.FromError(err)})
		}
	})
	m.HandleFunc("GET /api/guests", handle(func(*http.Request) (any, error) { return guests.Names(s.host), nil }))
	m.HandleFunc("GET /api/gpus/{bdf}/backups/{name}", func(w http.ResponseWriter, r *http.Request) {
		p := s.fw.Backup(r.PathValue("bdf"), r.PathValue("name"))
		if p == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(p)+`"`)
		http.ServeFile(w, r, p)
	})
	m.HandleFunc("GET /api/gpus/{bdf}/backups", card(func(_ *http.Request, g *model.GPU) (any, error) { return s.fw.Backups(g.BDF), nil }))

	m.HandleFunc("GET /api/firmware/images", handle(func(*http.Request) (any, error) { return s.fw.Images(), nil }))
	m.HandleFunc("POST /api/firmware/images", handle(func(r *http.Request) (any, error) {
		return s.fw.Import(r.Context(), filepath.Base(r.URL.Query().Get("name")), r.Body)
	}))
	m.HandleFunc("DELETE /api/firmware/images/{sha}", handle(func(r *http.Request) (any, error) { return nil, s.fw.Delete(r.PathValue("sha")) }))
	m.HandleFunc("GET /api/firmware/sources", handle(func(*http.Request) (any, error) { return s.fw.Sources(), nil }))

	m.HandleFunc("GET /api/downloads", handle(func(r *http.Request) (any, error) { return s.downloads.State(r.Context()), nil }))
	m.HandleFunc("DELETE /api/downloads/drivers/{id}", handle(func(r *http.Request) (any, error) { return nil, s.downloads.Drop(r.PathValue("id")) }))
	m.HandleFunc("POST /api/downloads/drivers/{id}/link", handle(func(r *http.Request) (any, error) { return nil, s.downloads.Share(r.PathValue("id"), true) }))
	m.HandleFunc("DELETE /api/downloads/drivers/{id}/link", handle(func(r *http.Request) (any, error) { return nil, s.downloads.Share(r.PathValue("id"), false) }))

	m.HandleFunc("GET /api/doctor", handle(func(r *http.Request) (any, error) {
		return s.examine(r.Context()), nil
	}))
	m.HandleFunc("GET /api/bundle", s.getBundle)
	m.HandleFunc("GET /api/config", handle(func(*http.Request) (any, error) { return s.store.Get(), nil }))
	m.HandleFunc("PUT /api/config/settings", handle(func(r *http.Request) (any, error) {
		var patch struct {
			Polling    *string
			AlertTempC *int
			Downloads  *string
			IntelNews  *bool
		}
		if err := decode(r, &patch); err != nil {
			return nil, err
		}
		err := s.store.Update(func(c *config.Config) error {
			n := &c.Settings
			if patch.Polling != nil {
				n.Polling = *patch.Polling
			}
			if patch.AlertTempC != nil {
				n.AlertTempC = *patch.AlertTempC
			}
			if patch.Downloads != nil {
				n.Downloads = *patch.Downloads
			}
			if patch.IntelNews != nil {
				n.IntelNews = *patch.IntelNews
			}
			if !slices.Contains([]string{"adaptive", "always", "viewers"}, n.Polling) || n.AlertTempC < 0 || n.AlertTempC > 120 || n.Downloads != "" && !slices.Contains(downloads.Modes, n.Downloads) {
				return errBody
			}
			return nil
		})
		s.downloads.Poke()
		return nil, err
	}))

	m.HandleFunc("POST /api/demo/{action}", handle(func(r *http.Request) (any, error) {
		s.demoMu.Lock()
		defer s.demoMu.Unlock()
		f := s.opt.Demo[r.PathValue("action")]
		if f == nil || s.engine.Busy() {
			return nil, errBody
		}
		f()
		s.state.refresh()
		s.hub.send("state", nil)
		return nil, nil
	}))

	m.HandleFunc("POST /api/plans", handle(s.postPlan))
	m.HandleFunc("POST /api/plans/{id}/apply", handle(func(r *http.Request) (any, error) {
		var a plan.Approval
		if err := decode(r, &a); err != nil {
			return nil, err
		}
		j, err := s.engine.Apply(r.PathValue("id"), a)
		if errors.Is(err, plan.ErrUnknown) {
			j, err = s.local.Apply(r.PathValue("id"), a)
			if errors.Is(err, plan.ErrBusy) && s.downloads.Yield() {
				j, err = s.local.Apply(r.PathValue("id"), a)
			}
		}
		return j, err
	}))
	m.HandleFunc("GET /api/jobs", handle(func(*http.Request) (any, error) {
		all := append(s.engine.Jobs(), s.local.Jobs()...)
		slices.SortFunc(all, func(a, b *plan.Job) int { return b.Started.Compare(a.Started) })
		return all, nil
	}))
	m.HandleFunc("GET /api/jobs/{id}", handle(func(r *http.Request) (any, error) {
		for _, e := range []*plan.Engine{s.engine, s.local} {
			if j := e.Job(r.PathValue("id")); j != nil {
				return j, nil
			}
		}
		return nil, plan.ErrUnknown
	}))
	m.HandleFunc("POST /api/jobs/{id}/cancel", handle(func(r *http.Request) (any, error) {
		if s.engine.Cancel(r.PathValue("id")) == nil {
			return nil, nil
		}
		return nil, s.local.Cancel(r.PathValue("id"))
	}))
	m.HandleFunc("GET /api/audit", handle(func(*http.Request) (any, error) { return s.audit() }))
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	ok := s.opt.Open || s.auth.valid(r)
	b := map[string]any{"authenticated": ok}
	if ok {
		i := s.host.Info()
		s.auth.mu.Lock()
		b["generated"] = s.auth.stored.Generated && !s.opt.Open
		b["apiToken"] = s.auth.stored.APIToken
		s.auth.mu.Unlock()
		b["readOnly"], b["simulated"], b["version"] = i.ReadOnly, i.Simulated, s.opt.Version
	}
	reply(w, http.StatusOK, b)
}

func (s *Server) postLogin(w http.ResponseWriter, r *http.Request) {
	var b struct{ Password string }
	if err := decode(r, &b); err != nil {
		reply(w, http.StatusBadRequest, errorBody{Error: i18n.FromError(err)})
		return
	}
	token, wait := s.auth.login(w, r, b.Password)
	switch {
	case token != "":
		reply(w, http.StatusOK, map[string]string{"token": token})
	case wait > 0:
		n := int(wait.Seconds()) + 1
		reply(w, http.StatusTooManyRequests, errorBody{RetryAfter: n, Error: i18n.F("Demasiados intentos. Espera %d segundos.", "Too many attempts. Wait %d seconds.", n)})
	default:
		reply(w, http.StatusUnauthorized, errorBody{Error: i18n.T("La contraseña no es correcta.", "The password is not correct.")})
	}
}

// postLogout does not ask for the token: a browser that has lost it must still be
// able to close its session.
func (s *Server) postLogout(w http.ResponseWriter, r *http.Request) {
	s.auth.logout(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) postPassword(r *http.Request) (any, error) {
	var b struct{ Current, Next string }
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	end, err := s.auth.turn(r.Context())
	if err != nil {
		return nil, err
	}
	defer end()
	if !s.auth.check(b.Current) {
		return nil, i18n.Err("La contraseña actual no es correcta.", "The current password is not correct.")
	}
	if len(b.Next) < minPassword {
		return nil, i18n.Err("La contraseña nueva debe tener al menos %d caracteres.", "The new password must have at least %d characters.", minPassword)
	}
	return nil, s.auth.set(b.Next, false)
}

func (s *Server) getMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.opt.Open && !s.auth.valid(r) && !s.auth.validToken(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	s.tele.WriteMetrics(w)
}

type planRequest struct {
	Kind   string              `json:"kind"`
	GPU    string              `json:"gpu"`
	SRIOV  *model.SRIOVConfig  `json:"sriov"`
	Tuning *model.TuningConfig `json:"tuning"`
	Images []string            `json:"images"`
	Source string              `json:"source"`
	Block  bool                `json:"block"`
	Mode   model.Mode          `json:"mode"`
	Params map[string]bool     `json:"params"`
	// Preset is a ready-made split to go with boot.mode, by its id.
	Preset string `json:"preset"`
	// Install is for boot.service.
	Install bool `json:"install"`
}

func (s *Server) postPlan(r *http.Request) (any, error) {
	var q planRequest
	if err := decode(r, &q); err != nil {
		return nil, err
	}
	if err := s.follow(); err != nil {
		return nil, i18n.Err("No se puede escribir en la carpeta de datos de Cefiro, así que no se prepara ningún cambio: %v", "Cefiro's data folder cannot be written, so no change is prepared: %v", err)
	}
	s.state.drop() // decide on fresh data
	st := s.state.get()
	var g *model.GPU
	if q.GPU != "" {
		if g = s.gpu(q.GPU); g == nil {
			return nil, errNoGPU
		}
		if s.fw.Flashing(g.BDF) {
			return nil, i18n.Err("Se está escribiendo el firmware de esta tarjeta. No se puede cambiar nada más en ella hasta que termine.", "This card's firmware is being written. Nothing else can be changed on it until that ends.")
		}
	}
	var decision func() string
	var initial string
	if g != nil && (q.Kind == "sriov.apply" || q.Kind == "sriov.disable" || q.Kind == "tuning.apply") {
		decision = func() string {
			c := s.store.Card(g)
			var fields []any
			if q.Kind == "tuning.apply" {
				fields = []any{c.Tuning, c.BootPower}
			} else {
				fields = []any{c.Mode, c.SRIOV, c.Staged}
			}
			b, _ := json.Marshal(fields)
			return string(b)
		}
		initial = decision()
	}
	p, err := s.plan(r.Context(), st, g, q)
	if err != nil {
		return nil, err
	}
	p.Kind = q.Kind
	var mode model.Mode
	if g != nil {
		mode = s.store.Card(g).Mode
	}
	remembered(p, st, mode)
	if p.Local {
		return s.local.Submit(p), nil
	}
	if s.host.Info().Problem != "" {
		p.Block("host-access", i18n.T("No se puede comprobar el uso de la tarjeta", "Cannot check whether the card is in use"), i18n.T("Cefiro no tiene acceso completo al host.", "Cefiro does not have full access to the host."), i18n.T("Revisa los permisos y el espacio de procesos del contenedor.", "Check the container permissions and process namespace."))
	}
	if decision != nil {
		p.Require(func() bool { return decision() == initial })
	}
	if g != nil && p.OnSuccess != nil && (decision != nil || q.Kind == "boot.mode") {
		save := p.OnSuccess
		p.OnSuccess = func() error {
			if err := save(); err != nil {
				return err
			}
			if s.store.Pending(g.BDF) {
				return i18n.Err("Guardado en Cefiro, pero el servicio de arranque aún no tiene los cambios. Se reintentará. Compruébalo antes de reiniciar.", "Saved in Cefiro, but the boot service has not received the changes yet. Cefiro will retry. Check before restarting.")
			}
			return nil
		}
	}
	return s.engine.Submit(p), nil
}

// How long a card has to tell about its firmware when the question is only part of
// something else, and how old may be what it told before a plan that ends in a restart:
// in between somebody else may have written an FWDATA that takes partitions away.
var answerIn, recent = 6 * time.Second, time.Minute

func (s *Server) plan(ctx context.Context, st *model.State, g *model.GPU, q planRequest) (result *plan.Plan, failure error) {
	h := s.host
	fw := map[string]*model.FirmwareState{}
	switch q.Kind {
	case "boot.params", "boot.mode", "firmware.flash", "sriov.apply":
		cards := st.GPUs
		if g != nil && q.Kind == "sriov.apply" {
			cards = []*model.GPU{g}
		} else if g != nil && q.Kind == "firmware.flash" { // its own plan reads that one
			cards = slices.DeleteFunc(slices.Clone(cards), func(c *model.GPU) bool { return c.BDF == g.BDF })
		}
		fw = s.fw.Within(ctx, cards, recent, answerIn)
		// Keep the readings that determined the restart warnings. A later
		// refresh can change them without changing any live PCI attribute.
		var checks []func() bool
		for _, card := range cards {
			if f := fw[card.BDF]; f != nil {
				checks = append(checks, s.fw.StillCurrent(card, f))
			}
		}
		defer func() {
			if failure == nil && result != nil {
				for _, check := range checks {
					result.Require(check)
				}
			}
		}()
		// A reading notes down what it finds, and what was known of the cards may no longer hold.
		if slices.ContainsFunc(cards, func(c *model.GPU) bool { return nextVFs(h, c, s.store.Card(c)) != c.NextVFs }) {
			s.state.drop()
			st = s.state.get()
			if g != nil {
				g = s.gpu(g.BDF)
			}
		}
	}
	switch q.Kind {
	case "firmware.fetch", downloads.DriverFetch:
		if s.downloads.Bringing(q.Source) {
			return nil, i18n.Err("Cefiro ya lo está descargando por su cuenta. Puedes seguirlo en la página Descargas.", "Cefiro is already downloading it by itself. You can follow it on the Downloads page.")
		}
		if q.Kind == downloads.DriverFetch {
			return s.downloads.PlanDriver(q.Source)
		}
		p, err := s.fw.PlanFetch(q.Source)
		if err == nil && h.Info().Simulated {
			p.Block("demo", i18n.T("La demo no descarga nada", "The demo downloads nothing"),
				i18n.T("Las imágenes de su biblioteca son inventadas.", "The images in its library are made up."), i18n.Text{})
		}
		return p, err
	case "fwupd.guard":
		return s.fw.PlanGuard(ctx, st.GPUs, q.Block)
	case "boot.params":
		p, err := boot.PlanParams(ctx, h, st.Host, q.Params)
		if err == nil {
			lowered(p, st.GPUs, fw)
		}
		return p, err
	case "boot.cleanup":
		return boot.PlanCleanup(ctx, h, st.Host, s.opt.Self, s.store)
	case "boot.service":
		return boot.PlanService(ctx, h, st.Host, q.Install, s.opt.Self, s.store)
	}
	if g == nil {
		return nil, errNoGPU
	}
	switch {
	case q.Kind == "sriov.apply" && q.SRIOV != nil:
		p, err := sriov.PlanApply(h, g, *q.SRIOV, s.store.Saver(g))
		if err == nil && atBoot(st, g.BDF, s.store.Card(g).Mode) {
			outlasts(p, g, fw[g.BDF], len(q.SRIOV.VFs))
		}
		return p, err
	case q.Kind == "sriov.disable":
		return sriov.PlanDisable(h, g, s.store.Saver(g))
	case q.Kind == "tuning.apply" && q.Tuning != nil:
		return tuning.PlanApply(h, g, s.fw.State(ctx, g, false).Profile, *q.Tuning, s.store.Card(g), s.store.Saver(g), s.hold)
	case q.Kind == "firmware.flash" && len(q.Images) > 0:
		p, err := s.fw.PlanFlash(ctx, g, q.Images)
		if err == nil {
			f := s.fw.State(ctx, g, false) // what the plan has just read
			if slices.ContainsFunc(f.Candidates, func(c model.Candidate) bool {
				return c.Image.Component == model.FWData && slices.Contains(q.Images, c.Image.SHA256) && c.Image.Profile != nil && c.Image.Profile.VFs >= g.HWTotalVFs
			}) {
				f = &model.FirmwareState{} // the one that waits is about to be replaced, with no partitions lost
			}
			fw[g.BDF] = f
			lowered(p, st.GPUs, fw)
		}
		return p, err
	case q.Kind == "firmware.backup":
		return s.fw.PlanBackup(ctx, g)
	case q.Kind == "boot.mode":
		want := boot.Choice{Mode: q.Mode, Params: q.Params}
		if q.Preset != "" {
			all := sriov.Presets(h, g)
			i := slices.IndexFunc(all, func(p sriov.Preset) bool { return p.ID == q.Preset })
			if i < 0 {
				return nil, i18n.Err("Ese reparto de ejemplo ya no vale para esta tarjeta. Recarga la página.", "That example split no longer suits this card. Reload the page.")
			}
			want.Split = &all[i].Config
		}
		p, err := boot.PlanMode(ctx, h, st.Host, g, want, s.opt.Self, s.store)
		if err == nil {
			parts := 0
			switch d := s.store.Card(g).SRIOV; {
			case q.Mode != model.ModeSRIOV:
			case want.Split != nil:
				parts = len(want.Split.VFs)
			case d != nil && len(d.VFs) > 0:
				parts = len(d.VFs)
			default:
				parts = len(g.VFs)
			}
			if to, yes := firmware.Shrinks(g, fw[g.BDF]); yes && to >= 0 && parts > to && !p.Blocked() {
				title, why := waits(g, fw[g.BDF], g.Model)
				p.Block("fwdata-waits", title, why, i18n.F("Así no se podrían crear al arrancar las %d de este reparto. Resuelve antes lo del firmware, o elige un reparto que quepa.", "The %d of this split could not be created at boot like that. Sort the firmware out first, or choose a split that fits.", parts))
				// Nor is everything in its place, nor is it time to restart.
				p.Steps, p.AfterDo = nil, nil
				p.Notices = slices.DeleteFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "nothing" })
			}
			kept(p, fw[g.BDF], g)
			lowered(p, st.GPUs, fw)
		}
		return p, err
	}
	return nil, errBody
}

// waits tells about the FWDATA of a card that waits for the restart and may take
// partitions away. name is for telling the card from others.
func waits(g *model.GPU, f *model.FirmwareState, name string) (title, why i18n.Text) {
	why, _, _ = firmware.Lowered(g, f)
	return i18n.F("Al reiniciar, la %s puede perder particiones", "The %s may lose partitions with the restart", name),
		i18n.T("Es por su configuración (FWDATA). "+why.ES, "It is about its configuration (FWDATA). "+why.EN)
}

// lowered corrects a plan that ends in a restart while some card has such an FWDATA: the
// packages that write the plans do not know about each other, nor about the other cards.
func lowered(p *plan.Plan, gpus []*model.GPU, fw map[string]*model.FirmwareState) {
	if p.Blocked() || len(p.Steps) == 0 && len(p.AfterDo) == 0 {
		return
	}
	end := slices.IndexFunc(p.AfterDo, func(n plan.Notice) bool { return n.Code == "reboot" || n.Code == "cold-boot" })
	restarts := end >= 0 || p.After == plan.Reboot || p.After == plan.ColdBoot
	var es, en []string // the cards with something to decide before
	rescue := false     // there the power cut is the cure
	for _, g := range gpus {
		own := p.GPU == g.BDF
		rescue = rescue || own && g.Survivability != ""
		code, name, of := "fwdata-waits", g.Model, i18n.T("la tarjeta", "the card")
		if !own && len(gpus) > 1 {
			code, name = code+"-"+g.BDF, g.Model+" ("+g.BDF+")"
			of = i18n.T("la "+name, "the "+name)
		}
		f := fw[g.BDF]
		_, first, yes := firmware.Lowered(g, f)
		if !yes && f != nil && f.Unread && restarts && g.HWTotalVFs > 0 && g.Survivability == "" {
			p.Notice(plan.Notice{Code: strings.Replace(code, "fwdata-waits", "fwdata-unread", 1), Level: plan.Warn,
				Title: i18n.F("La %s no contesta sobre su firmware", "The %s does not answer about its firmware", name),
				Body:  i18n.T("Si otro programa ha cambiado su configuración (FWDATA), el reinicio puede quitarle particiones, y Cefiro no ha podido comprobarlo.", "If another program has changed its configuration (FWDATA), the restart may take partitions away from it, and Cefiro has not been able to check."),
				Fix:   i18n.T("Míralo en la página Firmware antes de reiniciar.", "See the Firmware page before restarting.")})
		}
		if !yes || !own && !restarts {
			continue
		}
		title, why := waits(g, f, name)
		p.Notice(plan.Notice{Code: code, Level: plan.Warn, Ack: true, Title: title, Body: why})
		if first {
			es, en = append(es, of.ES), append(en, of.EN)
		}
	}
	if len(es) == 0 || end < 0 || rescue {
		return
	}
	n := &p.AfterDo[end]
	do := i18n.T("Antes, decide en la página Firmware qué hacer con la configuración de "+i18n.And(es, " y ")+".", "First decide on the Firmware page what to do about the configuration of "+i18n.And(en, " and ")+".")
	n.Level = plan.Warn
	if n.Code == "cold-boot" {
		n.Title, n.Body = i18n.T("No apagues ni reinicies todavía", "Do not shut down or restart yet"), i18n.T(do.ES+" "+n.Body.ES, do.EN+" "+n.Body.EN)
		return
	}
	n.Title, n.Body = i18n.T("No reinicies todavía", "Do not restart yet"), do
}

// outlasts corrects a split made now that the next boot is to repeat, when the card may
// not have room for it by then.
func outlasts(p *plan.Plan, g *model.GPU, f *model.FirmwareState, parts int) {
	to, yes := firmware.Shrinks(g, f)
	if !yes || to >= parts || p.Blocked() {
		return
	}
	title, why := waits(g, f, g.Model)
	p.Notice(plan.Notice{Code: "fwdata-waits", Level: plan.Warn, Ack: true, Title: title, Body: why})
	for _, list := range [][]plan.Notice{p.Notices, p.AfterDo} {
		for i := range list {
			if n := &list[i]; n.Code == "persist" {
				n.Code, n.Level = "persist-not", plan.Warn
				n.Title = i18n.T("En el próximo arranque puede que no se creen", "They may not be created at the next boot")
				n.Body = i18n.T("Este reparto queda guardado, pero la configuración (FWDATA) que espera al reinicio puede admitir menos particiones. En ese caso, el servicio de arranque no crea ninguna.", "This split is saved, but the configuration (FWDATA) that waits for the restart may take fewer partitions. In that case the boot service creates none.")
			}
		}
	}
}

// kept spares looking for an image that is already in the library.
func kept(p *plan.Plan, f *model.FirmwareState, g *model.GPU) {
	if f == nil || !slices.ContainsFunc(f.Candidates, func(c model.Candidate) bool {
		return c.Verdict == "same" && c.Image.Component == model.FWData && c.Image.Profile != nil && c.Image.Profile.VFs == g.HWTotalVFs
	}) {
		return
	}
	for i := range p.Notices {
		if n := &p.Notices[i]; n.Code == "firmware-from-vm" {
			n.Fix = i18n.T("La imagen de la configuración que lleva ahora ya está en la biblioteca: con ella podrás volver a ponerla. Comprueba el número de particiones cuando la tarjeta vuelva al host.", "The image of the configuration it has now is already in the library: with it you can put it back. Check the number of partitions when the card is back on the host.")
		}
	}
}

// atBoot reports whether the boot service splits the card at every boot. mode is the one
// saved for it.
func atBoot(st *model.State, bdf string, mode model.Mode) bool {
	return st.Boot.Service.Enabled && mode == model.ModeSRIOV && slices.ContainsFunc(st.Boot.Cards, func(c model.BootCard) bool { return c.BDF == bdf && c.Next == model.ModeSRIOV })
}

// remembered corrects what a plan says about restarts when the boot service is
// there to repeat it: the packages that write the plans do not know about it. mode
// is the one saved for the card. Without it the next boot may split the card all the
// same, but then it is a script that does, with its own split and when it wants.
func remembered(p *plan.Plan, st *model.State, mode model.Mode) {
	if !st.Boot.Service.Enabled {
		return
	}
	split := atBoot(st, p.GPU, mode)
	for _, list := range [][]plan.Notice{p.Notices, p.AfterDo} {
		for i := range list {
			switch n := &list[i]; {
			case n.Code == "persist" && split:
				n.Title = i18n.T("Las particiones volverán solas en cada arranque", "The partitions will come back by themselves on every start")
				n.Body = i18n.T("El servicio de arranque las crea con este mismo reparto, antes de que arranquen las máquinas.", "The boot service creates them with this same split, before the machines start.")
			case n.Code == "not-persistent":
				n.Title = i18n.T("Los ajustes volverán solos en cada arranque", "The settings will come back by themselves on every start")
				n.Body = i18n.T("La tarjeta no los guarda, pero el servicio de arranque los vuelve a poner cada vez.", "The card does not store them, but the boot service sets them again each time.")
			}
		}
	}
}

func (s *Server) doctorInput(ctx context.Context) doctor.Input {
	in := doctor.Input{State: s.state.get(), Firmware: map[string]*model.FirmwareState{}, Tuning: map[string]*model.TuningState{}, Samples: s.tele.Latest()}
	for _, g := range in.State.GPUs {
		f := s.fw.State(ctx, g, false)
		in.Firmware[g.BDF] = f
		in.Tuning[g.BDF] = tuning.State(s.host, g, f.Profile, s.store.Card(g), s.hold)
	}
	in.Config = s.store.Get() // last: reading the firmware may note down a write
	return in
}

// checks are those of the doctor and those that Cefiro has about itself.
func (s *Server) checks(ctx context.Context, in doctor.Input) []model.Check {
	out := doctor.Run(ctx, s.host, in)
	if c := s.downloads.Check(); c != nil {
		out = append(out, *c)
	}
	return out
}

// examine runs the doctor and keeps what it has seen in the kernel's log, which is
// slow to read: the Boot page needs it to advise.
func (s *Server) examine(ctx context.Context) []model.Check {
	out := s.checks(ctx, s.doctorInput(ctx))
	seen := boot.Seen{}
	for _, c := range out {
		bad := c.Status == "warn" || c.Status == "fail"
		seen.Hang = seen.Hang || c.ID == "pci.hang" && bad
		seen.NoRoom = seen.NoRoom || c.ID == "pci.window" && bad
	}
	if s.state.see(seen) {
		s.hub.send("state", nil)
	}
	return out
}

func (s *Server) getBundle(w http.ResponseWriter, r *http.Request) {
	in := s.doctorInput(r.Context())
	var buf bytes.Buffer
	if err := doctor.Bundle(r.Context(), s.host, in, s.checks(r.Context(), in), &buf); err != nil {
		reply(w, http.StatusInternalServerError, errorBody{Error: i18n.FromError(err)})
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="cefiro-gpu-manager-diagnostics-`+time.Now().UTC().Format("20060102-150405")+`.zip"`)
	_, _ = w.Write(buf.Bytes())
}

// audit returns the last jobs of the log, newest first.
func (s *Server) audit() ([]json.RawMessage, error) {
	const keep, tail = 100, 4 << 20
	out := []json.RawMessage{}
	f, err := os.Open(filepath.Join(s.opt.DataDir, "audit.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	if i, err := f.Stat(); err == nil && i.Size() > tail {
		if _, err := f.Seek(-tail, io.SeekEnd); err != nil {
			return nil, err
		}
		r.ReadBytes('\n') // the first line is probably cut
	}
	for {
		l, err := r.ReadBytes('\n')
		if json.Valid(l) && len(l) > 1 {
			out = append(out, l)
		}
		if err != nil {
			break
		}
	}
	slices.Reverse(out)
	return out[:min(len(out), keep)], nil
}
