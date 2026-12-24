package origin

import (
	"archive/zip"
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const (
	entryPro = `{"Id":929467,"GroupId":"741626","Version":"32.0.101.8976 - Q3.26","DisplayReleaseDate":"2026-09-25T00:00:00Z","IsBeta":false,
		"Files":[{"Url":"https://downloadmirror.intel.com/929467/gfx_win_101.8976.exe","Size":896547608}],
		"Components":[{"Category":"Graphics","Version":"32.0.101.8976","DetectionValues":["VEN_8086&DEV_E212"]}]}`
	entryGaming = `{"Id":934965,"GroupId":"785597","Version":"32.0.101.9261 WHQL Certified","DisplayReleaseDate":"2026-12-11T00:00:00Z","IsBeta":false,
		"Files":[{"Url":"https://downloadmirror.intel.com/934965/gfx_win_101.9261.zip","Size":901207000},{"Url":"https://downloadmirror.intel.com/934965/gfx_win_101.9261.exe","Size":901207632}],
		"Components":[{"Category":"Audio","Version":"10.1.2.3456"},{"Category":"Graphics","Version":"32.0.101.9261"}]}`
)

func feed(t *testing.T, name, text string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, f := range []struct{ name, text string }{{"meta.json", "{}"}, {name, text}} {
		w, err := z.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(f.text))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestInstallers(t *testing.T) {
	t.Parallel()
	pro := Installer{929467, "8976", true, "https://downloadmirror.intel.com/929467/gfx_win_101.8976.exe", 896547608, "2026-09-25"}
	gaming := Installer{934965, "9261", false, "https://downloadmirror.intel.com/934965/gfx_win_101.9261.exe", 901207632, "2026-12-11"}
	noDate, renamed := gaming, gaming
	noDate.Date = ""
	renamed.URL = "https://downloadmirror.intel.com/934965/a08/arc_9261.exe"
	in := func(old, new string) string { // the gaming entry with a change
		if !strings.Contains(entryGaming, old) {
			t.Fatalf("%q is not there", old)
		}
		return strings.ReplaceAll(entryGaming, old, new)
	}
	for _, c := range []struct {
		name, text string
		want       []Installer // nil: ErrFormat
	}{
		{"both", entryPro + "," + entryGaming, []Installer{pro, gaming}},
		{"other products", `{"Id":"x","GroupId":7},` + entryGaming + `,{"GroupId":"18649","Files":3},` + entryPro, []Installer{gaming, pro}},
		{"no components", entryPro + "," + in(`"Components"`, `"Parts"`), []Installer{pro, gaming}},
		{"no version but in the component", entryPro + "," + in("32.0.101.9261 WHQL Certified", "Q4.26"), []Installer{pro, gaming}},
		{"no date", entryPro + "," + in(`"2026-12-11T00:00:00Z"`, "null"), []Installer{pro, noDate}},
		{"another name", entryPro + "," + in("gfx_win_101.9261.exe", "a08/arc_9261.exe"), []Installer{pro, renamed}},
		{"beta", entryPro + "," + in(`"IsBeta":false`, `"IsBeta":true`), []Installer{pro}},
		{"no gaming", entryPro, nil},
		{"no pro", entryGaming, nil},
		{"nothing", "", nil},
		{"another host", entryPro + "," + in("downloadmirror.intel.com", "downloadmirror.intel.com.example.org"), nil},
		{"another user", entryPro + "," + in("downloadmirror.intel.com", "downloadmirror.intel.com@example.org"), nil},
		{"no TLS", entryPro + "," + in("https:", "http:"), nil},
		{"the number of another", entryPro + "," + in(".com/934965", ".com/934966"), nil},
		{"tiny", entryPro + "," + in("901207632", "1000"), nil},
		{"huge", entryPro + "," + in("901207632", "9012076320"), nil},
		{"no build at all", entryPro + "," + in("32.0.101.9261", "new"), nil},
		{"text for a size", entryPro + "," + in("901207632", `"901207632"`), nil},
	} {
		got, err := Installers(feed(t, "software-configurations.json", "\xef\xbb\xbf["+c.text+"]"))
		if !reflect.DeepEqual(got, c.want) || errors.Is(err, ErrFormat) != (c.want == nil) {
			t.Errorf("%s: %v %v", c.name, got, err)
		}
	}
	for name, b := range map[string][]byte{
		"empty":       nil,
		"a page":      []byte("<html>Request blocked</html>"),
		"other files": feed(t, "configurations.json", "["+entryPro+","+entryGaming+"]"),
		"not a list":  feed(t, "software-configurations.json", entryPro),
		"a bomb":      feed(t, "software-configurations.json", "["+entryPro+","+entryGaming+strings.Repeat(" ", maxFeed)+"]"),
	} {
		if got, err := Installers(b); got != nil || !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

func TestInstallersDamaged(t *testing.T) {
	t.Parallel()
	good := feed(t, "software-configurations.json", "["+entryPro+","+entryGaming+"]")
	for i := range good {
		Installers(good[:i])
		bad := bytes.Clone(good)
		bad[i] ^= 0x41
		Installers(bad)
	}
}

func TestIntelHost(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]bool{
		"intel.com": true, "downloadmirror.intel.com": true, "DSAdata.Intel.com": true,
		"": false, "notintel.com": false, "intel.com.example.org": false, ".com": false, "intel.com:444": false,
	} {
		if IntelHost(host) != want {
			t.Errorf("%q: %v", host, !want)
		}
	}
}
