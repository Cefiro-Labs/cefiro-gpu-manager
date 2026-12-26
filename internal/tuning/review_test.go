package tuning

import (
	"context"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

// One write that the driver swallows (kernels before 7.4 report success).
func TestReviewSwallowedWrite(t *testing.T) {
	o := newOven(t, "7.3", sim.GoldenB50)
	o.want(model.TuningConfig{HoldTemp: n(60)})
	o.run(10 * time.Minute)
	low := o.cap()
	t.Logf("held at %.0f W, %.0f C", low, o.temp())
	now := int64(low) * 1e6
	swallow := 1
	o.Hook(capFile, func() string { return strconv.FormatInt(now, 10) + "\n" }, func(v string) error {
		if swallow > 0 {
			swallow--
			return nil // success, nothing changed
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		now = n
		return err
	})
	o.load, o.chip, o.sink = 0.2, 0, 0
	o.run(10 * time.Minute)
	if o.cap() <= low || o.state().Hold.Failing {
		t.Fatalf("still held at %.0f W", o.cap())
	}
	o.hold.Release()
	if o.cap() != 70 {
		t.Fatalf("after release: %.0f W", o.cap())
	}
}

// A FWDATA that declares a minimum of 0 W.
func TestReviewFloorZero(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	o.profile.PowerMinW = 0
	o.rise = 200
	t.Logf("range: %+v", o.state().PowerCap)
	o.want(model.TuningConfig{HoldTemp: n(50)})
	for range 60 {
		o.run(10 * time.Second)
		for _, w := range o.writes() {
			if strings.HasSuffix(w, "power1_cap=0") {
				t.Fatalf("disabled power cap: %s", w)
			}
		}
	}
	t.Logf("never wrote 0; cap %.0f", o.cap())
}

func TestReviewPowerCapZero(t *testing.T) {
	r := newRig(t, "7.2", sim.GoldenB50)
	r.profile.PowerMinW = 0
	p, err := PlanApply(r, r.g, r.profile, model.TuningConfig{PowerCap: n(0)}, &r.card, r.save, r.hold)
	if err == nil {
		t.Fatalf("zero power cap accepted: %+v", p)
	}
}

// At boot the guard cannot be turned on, or is not there.
func TestReviewProvisionWithoutGuard(t *testing.T) {
	weak := model.TuningConfig{FanMode: "manual", FanCurve: points(30, 10, 90, 10)}
	for _, name := range []string{"guard write fails", "guard missing"} {
		r := newRig(t, "7.5", sim.GoldenB50)
		r.WriteAttr(guardFile(bdf), "0")
		r.writes()
		if name == "guard missing" {
			r.Drop("/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/" + bdf + "/tjmax_fan_control_enable")
		} else {
			r.OnWrite = func(p, v string) error {
				if strings.HasSuffix(p, "tjmax_fan_control_enable") {
					return syscall.EIO
				}
				return nil
			}
		}
		e := plan.NewExec(context.Background(), r, nil)
		err := Provision(e, r.g, weak)
		s := r.state()
		if err == nil || s.Fan.Mode == "manual" {
			t.Fatalf("%s: provision err=%v, writes=%v, fan=%+v", name, err, r.writes(), s.Fan)
		}
	}
}
