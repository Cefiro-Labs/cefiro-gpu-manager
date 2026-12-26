package origin

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Installer is a Windows driver of the feed that Intel's own assistant reads.
type Installer struct {
	ID    int    // of the download: one build can have more than one
	Build string // "9261", the last number of 32.0.101.9261
	Pro   bool   // from the Pro drivers, not from the gaming ones
	URL   string
	Bytes int64
	Date  string // 2006-01-02, empty if Intel does not say it
}

// The downloads of Intel that carry firmware for these cards.
const (
	groupPro    = "741626"
	groupGaming = "785597"
)

const (
	maxFeed = 4 << 20 // unpacked. Today it is 0.4 MB
	// Outside of this it is not a graphics driver. Today's are close to 900 MB.
	minInstaller, maxInstaller = 300 << 20, 2 << 30
)

var (
	installerURL = regexp.MustCompile(`^https://downloadmirror\.intel\.com/([0-9]{1,9})/[A-Za-z0-9._/-]+\.exe$`)
	driverBuild  = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+\.([0-9]{3,6})(?:[^0-9.]|$)`)
)

// download is an entry of the feed.
type download struct {
	ID      int    `json:"Id"`
	Version string // "32.0.101.9261 WHQL Certified"
	Beta    bool   `json:"IsBeta"`
	Date    string `json:"DisplayReleaseDate"`
	Files   []struct {
		URL  string `json:"Url"`
		Size int64
	}
	Components []struct{ Category, Version string }
}

// Installers reads the feed, which is a zip, and gives the current drivers of both
// groups. The ones Intel marks as beta are left out. It gives ErrFormat when a group is
// missing or has an entry it does not understand, because an empty answer would pass for
// "nothing new".
func Installers(feed []byte) ([]Installer, error) {
	b, err := unzip(feed, "software-configurations.json")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFormat, err)
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")), &entries); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFormat, err)
	}
	var list []Installer
	seen := map[string]bool{}
	for _, e := range entries {
		// What Intel changes in its other products is not our business.
		var of struct{ GroupID string }
		if json.Unmarshal(e, &of) != nil || of.GroupID != groupPro && of.GroupID != groupGaming {
			continue
		}
		var d download
		if err := json.Unmarshal(e, &d); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrFormat, err)
		}
		seen[of.GroupID] = true
		if d.Beta {
			continue
		}
		found := d.installers(of.GroupID == groupPro)
		if len(found) == 0 {
			return nil, fmt.Errorf("%w: no installer in the download %d of Intel", ErrFormat, d.ID)
		}
		list = append(list, found...)
	}
	for _, g := range []string{groupPro, groupGaming} {
		if !seen[g] {
			return nil, fmt.Errorf("%w: the group %s of Intel is missing", ErrFormat, g)
		}
	}
	return list, nil
}

// installers are those of its files that look like one. The name of the file is not
// looked at, since it has changed before: the signature decides.
func (d *download) installers(pro bool) (list []Installer) {
	i := Installer{ID: d.ID, Pro: pro, Build: d.build()}
	if i.Build == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, d.Date); err == nil {
		i.Date = t.Format(time.DateOnly)
	}
	for _, f := range d.Files {
		m := installerURL.FindStringSubmatch(f.URL)
		if m == nil || m[1] != strconv.Itoa(d.ID) || f.Size < minInstaller || f.Size > maxInstaller {
			continue
		}
		i.URL, i.Bytes = f.URL, f.Size
		list = append(list, i)
	}
	return list
}

// build is the number people know the driver by.
func (d *download) build() string {
	for i := len(d.Components) - 1; i >= 0; i-- {
		c := d.Components[i]
		if c.Category == "Graphics" {
			if m := driverBuild.FindStringSubmatch(c.Version); m != nil {
				return m[1]
			}
		}
	}
	if m := driverBuild.FindStringSubmatch(d.Version); m != nil {
		return m[1]
	}
	return ""
}

// unzip gives one file of a zip.
func unzip(b []byte, name string) ([]byte, error) {
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, err
	}
	for _, f := range z.File {
		if f.Name != name {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer r.Close()
		out, err := io.ReadAll(io.LimitReader(r, maxFeed+1))
		if err == nil && len(out) > maxFeed {
			err = fmt.Errorf("%s is too large", name)
		}
		return out, err
	}
	return nil, fmt.Errorf("%s is missing", name)
}

// IntelHost tells whether a host, without its port, is Intel's. It is for redirects.
func IntelHost(host string) bool {
	host = strings.ToLower(host)
	return host == "intel.com" || strings.HasSuffix(host, ".intel.com")
}
