package doctor

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
)

// klog holds the lines of the kernel log that concern the cards.
type klog struct {
	read  bool // some log could be read
	whole bool // it still has the messages of the boot
	lines []string
	prev  []string // the end of the previous boot: a hang leaves its trace there
}

var relevant = regexp.MustCompile(`\bxe\b|vfio|AMD-Vi|DMAR|\bAER\b|aer_|iommu|IOTLB|\bmei|pcieport|\bpci \d|pci_bus|\[drm\]|[Ll]ockdown|hard LOCKUP|Kernel panic`)

var relevantNeedles = []string{
	"xe", "vfio", "AMD-Vi", "DMAR", "AER", "aer_", "iommu", "IOTLB",
	"mei", "pcieport", "pci ", "pci_bus", "[drm]", "ockdown", "hard LOCKUP", "Kernel panic",
}

func isRelevant(line string) bool {
	for _, needle := range relevantNeedles {
		if strings.Contains(line, needle) {
			return relevant.MatchString(line)
		}
	}
	return false
}

// readLog reads the kernel log.
func readLog(ctx context.Context, h host.Host) klog {
	prev := make(chan []string, 1)
	go func() {
		defer func() {
			if recover() != nil {
				prev <- nil
			}
		}()
		s, _ := host.Output(ctx, h, journal("-1", "-n", "3000"))
		prev <- filterLog(s)
	}()

	var k klog
	for _, c := range []host.Cmd{
		{Name: "dmesg", OnHost: true, Timeout: 3 * time.Second},
		journal("0"), // longer memory, when the ring has already overwritten the boot
		{Name: "dmesg", Timeout: 3 * time.Second},
	} {
		// Consume the entire stream even when the captured output is capped.
		var mu sync.Mutex
		var lines []string
		var retained int
		var streamed, clipped bool
		c.OnLine = func(line string) {
			mu.Lock()
			defer mu.Unlock()
			streamed = true
			if !isRelevant(line) {
				return
			}
			// Keep the newest evidence within both a byte and a line budget.
			line = strings.TrimSpace(line)
			for len(lines) > 0 && (len(lines) >= 20000 || retained+len(line) > 8<<20) {
				retained -= len(lines[0])
				lines[0] = ""
				lines = lines[1:]
				clipped = true
			}
			lines = append(lines, line)
			retained += len(line)
		}
		s, err := host.Output(ctx, h, c)
		if err != nil || s == "" {
			continue
		}
		whole := strings.Contains(s[:min(len(s), 4096)], "Linux version")
		if !streamed {
			lines = filterLog(s)
		}
		if !k.read || whole {
			k.read, k.whole, k.lines = true, whole && !clipped, lines
		}
		if whole {
			break
		}
	}
	select {
	case k.prev = <-prev:
	case <-ctx.Done():
	}
	return k
}

func journal(boot string, extra ...string) host.Cmd {
	return host.Cmd{Name: "journalctl", OnHost: true, Timeout: 4 * time.Second,
		Args: append([]string{"-k", "-b", boot, "-q", "--no-pager", "--no-hostname", "-o", "short-monotonic"}, extra...)}
}

func filterLog(s string) []string {
	var out []string
	for l := range strings.Lines(s) {
		if l = strings.TrimSpace(l); isRelevant(l) {
			out = append(out, l)
		}
	}
	return out
}

// grep returns the lines that match, and that mention one of the addresses when
// some are given.
func grep(lines []string, re *regexp.Regexp, addrs ...string) []string {
	var out []string
	for _, l := range lines {
		if re.MatchString(l) && (len(addrs) == 0 || mentions(l, addrs)) {
			out = append(out, l)
		}
	}
	return out
}

func mentions(line string, addrs []string) bool {
	for _, a := range addrs {
		if a != "" && strings.Contains(line, a) {
			return true
		}
	}
	return false
}

// last is the position of the last line that matches, -1 when none does.
func last(lines []string, re *regexp.Regexp, addrs ...string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if re.MatchString(lines[i]) && (len(addrs) == 0 || mentions(lines[i], addrs)) {
			return i
		}
	}
	return -1
}

// bus is the prefix shared by the card and all its VFs: the GPU sits alone on a
// bus behind the card's own switch.
func bus(g *model.GPU) string { return g.BDF[:8] }

var stamp = regexp.MustCompile(`^\[\s*[\d.]+\]\s*(kernel: )?`)

// evidence keeps the last few different lines.
func evidence(lines []string) string {
	const most, width = 4, 220
	var out []string
	seen := map[string]bool{}
	for i := len(lines) - 1; i >= 0 && len(out) < most; i-- {
		key := stamp.ReplaceAllString(lines[i], "")
		if seen[key] {
			continue
		}
		seen[key] = true
		l := lines[i]
		if len(l) > width {
			l = strings.ToValidUTF8(l[:width], "") + "..."
		}
		out = append([]string{l}, out...)
	}
	return strings.Join(out, "\n")
}
