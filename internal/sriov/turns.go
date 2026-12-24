package sriov

import (
	"time"

	"cefiro-gpu-manager/internal/model"
)

// QuantumUnit is the turn, in milliseconds, of a weight of 1. The hardware has no
// priority that can be set per VF: giving one machine more of the GPU means
// giving it longer turns. Short ones feel smooth; people report that 4 ms works
// well for desktops.
const QuantumUnit = 4

// WindowsPatience is how long Windows waits for the GPU before it takes it for
// hung and restarts its driver.
const WindowsPatience = 2 * time.Second

// Waits tells how long a function (0 is the host) may have to wait for the GPU
// when all the others are busy: normally, each uses up its turn; at worst, each
// also has to be stopped by force. -1 means that there is no limit.
func Waits(c model.SRIOVConfig, fn int) (normal, worst time.Duration) {
	for k := 0; k <= len(c.VFs); k++ {
		if k == fn {
			continue
		}
		eq, pt := turns(c, k)
		if eq == 0 {
			return -1, -1
		}
		normal += time.Duration(eq) * time.Millisecond
		if pt == 0 {
			worst = -1
		} else if worst >= 0 {
			worst += time.Duration(eq)*time.Millisecond + time.Duration(pt)*time.Microsecond
		}
	}
	return normal, worst
}

// Share is the part of the GPU, from 0 to 1, that a function gets when all of
// them are busy. It is 0 when some turn has no end, so there is no telling.
func Share(c model.SRIOVConfig, fn int) float64 {
	var sum, own int
	for k := 0; k <= len(c.VFs); k++ {
		eq, _ := turns(c, k)
		if eq == 0 {
			return 0
		}
		sum += eq
		if k == fn {
			own = eq
		}
	}
	return float64(own) / float64(sum)
}
