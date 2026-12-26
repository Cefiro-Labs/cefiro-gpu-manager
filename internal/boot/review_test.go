package boot

import (
	"io/fs"
	"strings"
	"syscall"
	"testing"

	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

const reviewGrub = "/etc/default/grub"

// The disk fails while applying a plan that was prepared on a healthy host.
// The underlying files exist only in the simulator.
type reviewDiskError struct{ *sim.Host }

func (h reviewDiskError) ReadFile(p string) ([]byte, error) {
	if p == reviewGrub {
		return nil, syscall.EIO
	}
	return h.Host.ReadFile(p)
}
func (h reviewDiskError) WriteFile(p string, data []byte, mode fs.FileMode) error {
	if p == reviewGrub {
		return syscall.EIO
	}
	return h.Host.WriteFile(p, data, mode)
}

func TestReviewRollbackOnReadError(t *testing.T) {
	r := newRig(t, sim.Options{Platform: model.Debian, Cmdline: "pcie_aspm=off"})
	original, err := r.h.ReadFile(reviewGrub)
	if err != nil || len(original) == 0 {
		t.Fatal("missing initial grub file")
	}
	p, err := r.params(map[string]bool{"pcie_aspm=off": false, "pci=noats": true})
	if err != nil || p.Blocked() {
		t.Fatal("expected a valid boot plan", err)
	}
	edits := false
	for _, s := range p.Steps {
		edits = edits || s.File == reviewGrub
	}
	if !edits {
		t.Fatal("expected a grub edit")
	}
	e := plan.NewEngine(reviewDiskError{r.h}, "", nil)
	e.Submit(p)
	a := plan.Approval{Phrase: p.Phrase}
	for _, n := range p.Notices {
		if n.Ack {
			a.Acks = append(a.Acks, n.Code)
		}
	}
	j, err := e.Apply(p.ID, a)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.Job(j.ID).Status != plan.Failed {
		t.Fatal("expected a failed job")
	}
	after, err := r.h.ReadFile(reviewGrub)
	if err != nil || string(after) != string(original) {
		t.Fatalf("rollback lost %s (initially %d bytes): %v", reviewGrub, len(original), err)
	}
}

// A second writer commits while the first request is computing its steps,
// immediately before the engine records the first request for review.
func TestReviewLateFingerprint(t *testing.T) {
	r := newRig(t, sim.Options{Platform: model.Debian})
	first, err := r.params(map[string]bool{"pci=noats": true})
	if err != nil || first.Blocked() {
		t.Fatal("unable to plan first change", err)
	}
	second, err := r.params(map[string]bool{"iommu=pt": true})
	if err != nil || second.Blocked() {
		t.Fatal("unable to plan second change", err)
	}
	r.must(second)
	if option := r.param("iommu=pt"); option == nil || !option.Configured {
		t.Fatal("second change did not take effect")
	}
	p := r.eng.Submit(first)
	a := plan.Approval{Phrase: p.Phrase}
	for _, n := range p.Notices {
		if n.Ack {
			a.Acks = append(a.Acks, n.Code)
		}
	}
	j, err := r.eng.Apply(p.ID, a)
	if err == plan.ErrStale || err == plan.ErrBlocked {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = r.eng.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if option := r.param("iommu=pt"); option == nil || !option.Configured {
		t.Fatalf("first plan status=%s, previously saved iommu=pt disappeared", r.eng.Job(j.ID).Status)
	}
}

func TestUnraidBareKernelLine(t *testing.T) {
	for _, end := range []string{"\n", "\r\n"} {
		before := "  linux /bzimage" + end
		got, err := editLines(before, []edit{{param{key: "pci", val: "noats", list: true}, true}}, unraidGrubLine)
		if err != nil || got != "  linux /bzimage pci=noats"+end {
			t.Fatalf("%q: %v", got, err)
		}
	}
}

func TestMkinitcpioHookDoesNotCallItself(t *testing.T) {
	for _, tool := range tools {
		if tool.name != "mkinitcpio" {
			continue
		}
		for _, file := range tool.files([]entry{{bdf: "0000:03:00.0", ids: "0x8086:0xe212", driver: "vfio-pci"}}) {
			if file.path == "/usr/local/sbin/cefiro-gpu-manager-bind" {
				if !strings.Contains(file.content, "modprobe --ignore-install vfio-pci") || strings.Contains(file.content, "modprobe vfio-pci") {
					t.Fatal(file.content)
				}
				return
			}
		}
	}
	t.Fatal("missing mkinitcpio bind hook")
}
