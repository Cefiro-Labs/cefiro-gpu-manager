package firmware

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

// words of igsc for each part.
var igscPart = map[model.Component]string{
	model.FWCode: "fw", model.FWData: "fw-data", model.OpromCode: "oprom-code", model.OpromData: "oprom-data",
}

// versionCmd asks a card for the version of a part. The device is always named:
// without it igsc takes the first card it finds.
func versionCmd(mei string, c model.Component) host.Cmd {
	return host.Cmd{Name: "igsc", Args: []string{igscPart[c], "version", "--device", mei}, Safe: true, Timeout: 2 * time.Minute}
}

// updateCmd writes an image. No other igsc command that changes a card may exist
// in this program: --allow-downgrade and --force skip the checks that protect
// it, and "arbsvn commit" cannot be undone.
//
// It is never killed, because that could leave the memory half written. igsc gives
// up by itself long before the time limit, which only serves to warn.
func updateCmd(mei string, c model.Component, image string) host.Cmd {
	return host.Cmd{Name: "igsc", Args: []string{igscPart[c], "update", "--device", mei, "--image", image}, Timeout: time.Hour, MustFinish: true}
}

// asked lists the versions igsc wants from the card before it writes a part. If one
// does not come, it writes nothing.
func asked(c model.Component) []model.Component {
	if c == model.FWCode {
		return []model.Component{c}
	}
	return []model.Component{model.FWCode, c}
}

// version of a part, as the card reports it.
type version struct {
	Major, Minor  int
	Hotfix, Build int // OPROM only
	// FWDATA only. FITB: the card runs on a second copy of the configuration, and
	// that is the one igsc compares images with.
	Format, VCN, ArbSVN int
	FITB                bool
	Raw                 string
}

func (v version) String() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

func (v version) same(o version) bool { return v.String() == o.String() && v.Build == o.Build }

var (
	reTool   = regexp.MustCompile(`igsc version:?\s+v?(\d+)\.(\d+)(?:\.(\d+))?`)
	reFW     = regexp.MustCompile(`FW Version:\s*BMG__(\d+)\.(\d+)`)
	reMajor  = regexp.MustCompile(`Major Version:\s*(\d+)`)
	reOEM    = regexp.MustCompile(`OEM Manufacturing Data Version:\s*(\d+)`)
	reFITB   = regexp.MustCompile(`OEM Manufacturing Data Version FITB:\s*(\d+)`)
	reFormat = regexp.MustCompile(`Format\s+(\d+)`)
	reVCN    = regexp.MustCompile(`Major VCN:\s*(\d+)`)
	reArb    = regexp.MustCompile(`ARB SVN:\s*(\d+)`)
	reArb2   = regexp.MustCompile(`ARB SVN FITB:\s*(\d+)`)
	reOprom  = regexp.MustCompile(`OPROM (CODE|DATA) Version:((?:\s+[0-9A-Fa-f]{2}){8})`)
	reMinArb = regexp.MustCompile(`Minimal allowed ARB SVN is (\d+)`)
	reLabel  = regexp.MustCompile(`OEM Version:\s*([0-9a-f]+)`)
	reStatus = regexp.MustCompile(`Firmware status: (.+)`)
	reMarks  = regexp.MustCompile(`Progress\s+(\d+)/(\d+)`)
)

// notAvailable is how igsc prints a value the card does not have.
const notAvailable = 999999

func num(re *regexp.Regexp, s string) int {
	if f := re.FindStringSubmatch(s); f != nil {
		if n, err := strconv.Atoi(f[1]); err == nil {
			return n
		}
	}
	return notAvailable
}

// parseVersion reads the answer to versionCmd.
func parseVersion(c model.Component, out string) (version, error) {
	v := version{Raw: strings.TrimSpace(out)}
	bad := errors.New("unexpected answer from igsc: " + firstLine(v.Raw))
	switch c {
	case model.FWCode:
		f := reFW.FindStringSubmatch(out)
		if f == nil {
			return v, bad
		}
		v.Major, _ = strconv.Atoi(f[1])
		v.Minor, _ = strconv.Atoi(f[2])
	case model.FWData:
		v.Major, v.Minor, v.Format, v.VCN, v.ArbSVN = num(reMajor, out), num(reOEM, out), num(reFormat, out), num(reVCN, out), num(reArb, out)
		if v.Major == notAvailable || v.Minor == notAvailable || v.Format == notAvailable {
			return v, bad
		}
		if n := num(reFITB, out); n != notAvailable {
			v.FITB, v.Minor = true, n
			if a := num(reArb2, out); a != notAvailable {
				v.ArbSVN = a
			}
		}
		if v.VCN == notAvailable {
			v.VCN = 0
		}
		if v.ArbSVN == notAvailable {
			v.ArbSVN = 0
		}
	default:
		f := reOprom.FindStringSubmatch(out)
		if f == nil || (f[1] == "CODE") != (c == model.OpromCode) {
			return v, bad
		}
		b, err := hex.DecodeString(strings.Join(strings.Fields(f[2]), ""))
		if err != nil {
			return v, bad
		}
		word := func(i int) int { return int(b[i]) | int(b[i+1])<<8 }
		v.Major, v.Minor, v.Hotfix, v.Build = word(0), word(2), word(4), word(6)
	}
	return v, nil
}

// parseLabel reads the maker's note, which igsc prints byte by byte. It may come with
// a header: the text is the longest stretch that can be read.
func parseLabel(out string) string {
	f := reLabel.FindStringSubmatch(out)
	if f == nil {
		return ""
	}
	b, _ := hex.DecodeString(f[1])
	best := ""
	for _, s := range strings.FieldsFunc(string(b), func(r rune) bool { return r < ' ' || r > '~' }) {
		if len(s) > len(best) {
			best = s
		}
	}
	if len(best) < 4 { // chance, and not a text
		return ""
	}
	return strings.TrimSpace(best)
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// trouble extracts the reason of a failure. The status of the card goes to
// stdout and igsc's own message to stderr.
func trouble(r host.Result) string {
	var out []string
	if f := reStatus.FindStringSubmatch(r.Stdout); f != nil && !strings.Contains(f[1], "(0x0)") {
		out = append(out, strings.TrimSpace(f[1]))
	}
	for l := range strings.Lines(r.Stderr) {
		if l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "Error:")); l != "" {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return fmt.Sprintf("exit status %d", r.Code)
	}
	return strings.Join(out, "; ")
}

// query asks a card for the version of a part. A card that has just been written
// restarts and stays silent for a while, so it insists for as long as patience.
func (m *Manager) query(ctx context.Context, mei string, c model.Component, patience time.Duration) (version, error) {
	for end := time.Now().Add(patience); ; {
		r, err := m.h.Run(ctx, versionCmd(mei, c))
		if err == nil && r.Code != 0 {
			err = errors.New(trouble(r))
		}
		var v version
		if err == nil {
			v, err = parseVersion(c, r.Stdout)
		}
		if err == nil || ctx.Err() != nil || !time.Now().Before(end) {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, ctx.Err()
		case <-time.After(m.pause):
		}
	}
}

// toolVersion checks that igsc is there and recent enough.
func (m *Manager) toolVersion(ctx context.Context, chip string) (string, i18n.Text) {
	r, err := m.h.Run(ctx, host.Cmd{Name: "igsc", Args: []string{"-V"}, Safe: true, Timeout: 30 * time.Second})
	f := reTool.FindStringSubmatch(r.Stdout)
	if err != nil || f == nil {
		detail := firstLine(r.Stdout + r.Stderr)
		if err != nil {
			detail = err.Error()
		}
		return "", i18n.F(
			"No funciona igsc, la herramienta de Intel que lee y escribe el firmware. La imagen de Docker de Cefiro la trae; en una instalación nativa tiene que estar en el PATH. Detalle: %[1]s",
			"igsc, Intel's tool to read and write the firmware, does not work. Cefiro's Docker image includes it; a native install needs it in the PATH. Detail: %[1]s", detail)
	}
	v := make([]int, 3)
	for i := range v {
		v[i], _ = strconv.Atoi(f[i+1])
	}
	have := fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
	// Before 0.9.0 the rules for FWDATA were others; G31 cards came after 0.9.2.
	need := []int{0, 9, 0}
	if chip == "G31" {
		need = []int{0, 9, 3}
	}
	if slices.Compare(v, need) < 0 {
		return have, i18n.F(
			"La versión de igsc es demasiado antigua (%[1]s): hace falta la %[2]s o una posterior.",
			"This version of igsc is too old (%[1]s): %[2]s or later is needed.", have, fmt.Sprintf("%d.%d.%d", need[0], need[1], need[2]))
	}
	return have, i18n.Text{}
}
