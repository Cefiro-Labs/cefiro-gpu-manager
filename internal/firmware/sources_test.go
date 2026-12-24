package firmware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/fetch"
	"cefiro-gpu-manager/internal/fetch/fetchtest"
	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

func TestDownload(t *testing.T) {
	t.Parallel()
	rom := fwimage.Build(fwimage.Info{Component: model.OpromCode, Major: 23, Minor: 1070, Date: "2026-02-11"})
	pkg := cabinet(file{"rom.bin", rom})
	for _, c := range []struct{ name, sum, says string }{
		{"the package", sum256(pkg), ""},
		{"another one", strings.Repeat("0", 64), "no es el que se publicó"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := setup(t, sim.Options{})
			b.m.Client = fetch.New("1", fetchtest.Transport(t, func(w http.ResponseWriter, r *http.Request) { w.Write(pkg) }))
			p := b.m.fetch(&source{Source: model.Source{ID: "test", Name: "Test", Bytes: int64(len(pkg))}, url: "https://fwupd.org/x.cab", sum: c.sum, exact: true, tag: "test"}, false)
			bilingual(t, p)
			if !p.Local {
				t.Error("not local")
			}
			j := b.run(p, plan.Approval{})
			if (j.Status == plan.Done) != (c.says == "") || j.Error != nil && !strings.Contains(j.Error.ES, c.says) {
				t.Errorf("%s: %+v", j.Status, j.Error)
			}
			if got := b.m.item(sum256(rom)) != nil; got != (c.says == "") {
				t.Errorf("in the library: %v", got)
			}
			if left, _ := os.ReadDir(b.m.tmpDir()); len(left) != 0 {
				t.Errorf("temporary files left: %v", left)
			}
		})
	}
}

func sum256(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func TestDownloadCanBeCancelled(t *testing.T) {
	t.Parallel()
	b := setup(t, sim.Options{})
	started := make(chan bool)
	b.m.Client = fetch.New("1", fetchtest.Transport(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte("MSCF"))
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	p := b.e.Submit(b.m.fetch(&source{Source: model.Source{ID: "test", Bytes: 1000}, url: "https://fwupd.org/x.cab"}, false))
	j, err := b.e.Apply(p.ID, plan.Approval{})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := b.e.Cancel(j.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.e.WaitIdle(ctx); err != nil {
		t.Fatal("it did not stop")
	}
	if left, _ := os.ReadDir(b.m.tmpDir()); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestSources(t *testing.T) {
	t.Parallel()
	b := setup(t, sim.Options{})
	for _, s := range b.m.Sources() {
		p, err := b.m.PlanFetch(s.ID)
		if err != nil {
			t.Fatal(err)
		}
		bilingual(t, p)
		if s.Have || len(p.Steps) != 2 || len(p.Steps[0].Commands) == 0 {
			t.Errorf("%+v", p)
		}
	}
	if _, err := b.m.PlanFetch("https://example.com/x.exe"); err == nil {
		t.Error("accepted an unknown source")
	}
}
