package origin

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha1"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/i18n"
)

// Cab is a package on LVFS with firmware for these cards.
type Cab struct {
	SHA256, URL, File string
	Bytes             int64 // a hint: it may be off by some bytes
	Images            []Image
}

// Image is a firmware image inside a Cab.
type Image struct {
	SHA256, File string
	Version      string // as LVFS writes it: 23.1066.0.0 is what the card calls 23.1066
	Previous     bool   // the one before the current, "_recovery" in the file name
}

// ErrFormat means that the publisher changed its format: it is not the same as "nothing
// new".
var ErrFormat = i18n.Err(
	"Lo publicado no tiene el formato que conoce esta versión de Cefiro, así que no se sabe si hay algo nuevo.",
	"What is published does not have the format that this version of Cefiro knows, so it is not known whether there is anything new.")

var (
	errJcat = i18n.Err(
		"La firma del catálogo de LVFS ha llegado dañada o incompleta.",
		"The signature of LVFS's catalogue arrived damaged or incomplete.")
	errUnsigned = i18n.Err(
		"No se ha podido confirmar que el catálogo sea de LVFS, así que no se usa.",
		"It could not be confirmed that the catalogue comes from LVFS, so it is not used.")
	errCatalogue = i18n.Err(
		"El catálogo de LVFS está dañado o incompleto.",
		"LVFS's catalogue is damaged or incomplete.")
)

// The bounds are several times what LVFS publishes today.
const (
	maxJcat       = 4 << 20
	maxBlobs      = 16 // signatures tried
	maxCatalogue  = 128 << 20
	maxComponent  = 1 << 20
	maxCab        = 64 << 20
	maxListed     = 1000 // packages, and images in each
	minComponents = 1000 // the whole catalogue has 4566
)

// The one fwupd installs, from data/pki in its repository.
//
//go:embed roots/LVFS-CA.pem
var lvfsCA []byte

// lvfsRoots is who may sign the catalogue.
var lvfsRoots = func() *x509.CertPool {
	p := x509.NewCertPool()
	p.AppendCertsFromPEM(lvfsCA)
	return p
}()

var (
	catalogueName = regexp.MustCompile(`^firmware-[0-9]{4,8}-stable\.xml\.(zst|xz)$`)
	// What a name or a version may look like, because they end up on screen and in paths.
	plainName = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z ._+-]{0,127}$`)
	shaText   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// jcatItem is a file that a .jcat signs.
type jcatItem struct {
	ID    string `json:"Id"`
	Blobs []struct {
		Kind int // 3 is PKCS#7
		Data string
	}
}

func readJcat(b []byte) ([]jcatItem, error) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errJcat, err)
	}
	zr.Multistream(false) // LVFS adds some bytes at the end on purpose
	text, err := io.ReadAll(io.LimitReader(zr, maxJcat+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errJcat, err)
	}
	if len(text) > maxJcat {
		return nil, fmt.Errorf("%w: it is too large", errJcat)
	}
	var j struct{ Items []jcatItem }
	if err := json.Unmarshal(text, &j); err != nil {
		return nil, fmt.Errorf("%w: %w", errJcat, err)
	}
	return j.Items, nil
}

// Catalogue is the versioned name of the catalogue that a .jcat signs, such as
// firmware-09301-stable.xml.zst. Nothing vouches for the name: it only tells which file
// to download, and VerifyCatalogue decides about that one.
func Catalogue(jcat []byte) (name string, err error) {
	items, err := readJcat(jcat)
	if err != nil {
		return "", err
	}
	for _, i := range items {
		if catalogueName.MatchString(i.ID) {
			return i.ID, nil
		}
	}
	return "", fmt.Errorf("%w: the .jcat names no catalogue", ErrFormat)
}

// VerifyCatalogue checks that LVFS signed these data, the catalogue as it was downloaded.
// It returns when it signed them, which is signed too.
func VerifyCatalogue(jcat, data []byte) (at time.Time, err error) {
	items, err := readJcat(jcat)
	if err != nil {
		return at, err
	}
	if len(data) == 0 {
		return at, errCatalogue
	}
	// One good signature is enough. The post-quantum one that comes along does not say what
	// it signs, so it proves nothing.
	list := signatures(items)
	why := []error{fmt.Errorf("%d signatures", len(list))}
	for _, s := range list {
		if at, err = lvfsSigned(s, data, false); err == nil {
			return at, nil
		}
		why = append(why, err)
	}
	return at, fmt.Errorf("%w: %w", errUnsigned, errors.Join(why...))
}

func signatures(items []jcatItem) (out []string) {
	for _, i := range items {
		for _, b := range i.Blobs {
			if b.Kind == 3 {
				out = append(out, b.Data)
			}
		}
	}
	return out[:min(len(out), maxBlobs)]
}

func lvfsSigned(text string, data []byte, historical bool) (at time.Time, err error) {
	p, _ := pem.Decode([]byte(text))
	if p == nil {
		return at, errPKCS7
	}
	m, err := parse(p.Bytes)
	if err != nil {
		return at, err
	}
	if m.at.IsZero() {
		return at, errors.New("the signature has no date")
	}
	opts := x509.VerifyOptions{Roots: lvfsRoots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning}}
	if historical {
		if m.at.After(time.Now().Add(24 * time.Hour)) {
			return at, errors.New("the signature date is in the future")
		}
		opts.CurrentTime = m.at
	} else {
		opts.CurrentTime = time.Now()
	}
	s, err := m.verify(data, opts)
	if err != nil && historical {
		var ce x509.CertificateInvalidError
		if errors.As(err, &ce) && ce.Reason == x509.Expired {
			opts.CurrentTime = time.Now()
			s, err = m.verify(data, opts)
		}
	}
	if err != nil {
		return at, err
	}
	return s.at.UTC(), nil
}

// LVFSHost tells whether a host is one of LVFS's, for addresses and redirects.
func LVFSHost(host string) bool {
	host = strings.ToLower(host)
	return host == "fwupd.org" || strings.HasSuffix(host, ".fwupd.org")
}

// lvfsComponent is what is read of a component: a part of a card, with its releases.
type lvfsComponent struct {
	Firmware string   `xml:"id,attr"` // a number that grows with each package
	Type     string   `xml:"type,attr"`
	ID       string   `xml:"id"`
	GUIDs    []string `xml:"provides>firmware"`
	Custom   []struct {
		Key   string `xml:"key,attr"`
		Value string `xml:",chardata"`
	} `xml:"custom>value"`
	Releases []lvfsRelease `xml:"releases>release"`
}

type lvfsRelease struct {
	Version   string    `xml:"version,attr"`
	Checksums []lvfsSum `xml:"checksum"`
	Artifacts []struct {
		Location  string    `xml:"location"`
		Checksums []lvfsSum `xml:"checksum"`
		Sizes     []struct {
			Type  string `xml:"type,attr"`
			Bytes string `xml:",chardata"`
		} `xml:"size"`
	} `xml:"artifacts>artifact"`
}

type lvfsSum struct {
	Type   string `xml:"type,attr"`
	Target string `xml:"target,attr"`
	File   string `xml:"filename,attr"`
	Value  string `xml:",chardata"`
}

// battlemage holds the GUIDs of the parts that go by model. The other parts go by board
// too, and not every board is known.
var battlemage = func() map[string]bool {
	out := map[string]bool{}
	for d := range strings.FieldsSeq("E202 E209 E20B E20C E20D E210 E211 E212 E215 E216 E220 E221 E222 E223") {
		for _, part := range []string{"FWCODE", "OPROMCODE"} {
			instance := `PCI\VEN_8086&DEV_` + d + `&PART_` + part
			out[lvfsGUID(instance)], out[lvfsGUID(instance+"_RECOVERY")] = true, true
		}
	}
	return out
}()

// lvfsGUID is what fwupd makes of an instance ID: a version 5 UUID in the DNS space.
func lvfsGUID(instance string) string {
	space := []byte{0x6b, 0xa7, 0xb8, 0x10, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	b := sha1.Sum(append(space, instance...))
	b[6], b[8] = b[6]&0x0f|0x50, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ours tells whether a component is for these cards. fwupd handles Intel's other cards
// with the same protocol. The prefix covers the boards nobody has told us about.
func (c *lvfsComponent) ours() bool {
	gsc := false
	for _, v := range c.Custom {
		gsc = gsc || v.Key == "LVFS::UpdateProtocol" && strings.TrimSpace(v.Value) == "com.intel.gsc"
	}
	return gsc && c.Type == "firmware" && (strings.HasPrefix(c.ID, "com.intel.arc.b") ||
		slices.ContainsFunc(c.GUIDs, func(g string) bool { return battlemage[strings.ToLower(strings.TrimSpace(g))] }))
}

// Cabs reads LVFS's catalogue, already unpacked and verified, and lists the packages with
// firmware for Battlemage cards, the newest first. Images for other cards that come in the
// same package are left out. If one of them does not follow the rules it gives ErrFormat
// and no list, so that a package cannot go missing without a word.
func Cabs(r io.Reader) ([]Cab, error) {
	m := &meter{r: r, total: maxCatalogue, left: maxComponent}
	d := xml.NewDecoder(m)
	all, depth, found := 0, 0, map[string]*lvfsCab{}
	for {
		t, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errCatalogue, err)
		}
		switch t := t.(type) {
		case xml.EndElement:
			depth--
		case xml.StartElement:
			if depth++; depth != 2 || t.Name.Local != "component" {
				continue
			}
			var c lvfsComponent
			m.left = maxComponent
			if err := d.DecodeElement(&c, &t); err != nil {
				return nil, fmt.Errorf("%w: %w", errCatalogue, err)
			}
			depth--
			m.left = maxComponent
			if all++; !c.ours() {
				continue
			}
			for i := range c.Releases {
				if err := c.Releases[i].add(found, c.Firmware); err != nil {
					return nil, fmt.Errorf("%w: %.100q: %v", ErrFormat, c.ID, err)
				}
			}
		}
	}
	if all < minComponents || len(found) == 0 {
		return nil, fmt.Errorf("%w: %d components, %d packages for these cards", ErrFormat, all, len(found))
	}
	return sorted(found), nil
}

// meter bounds what is read: in all, and for each component.
type meter struct {
	r           io.Reader
	total, left int64
}

func (m *meter) Read(b []byte) (int, error) {
	n := min(int64(len(b)), m.total, m.left)
	if n == 0 && len(b) > 0 {
		return 0, errors.New("it is too large")
	}
	got, err := m.r.Read(b[:n])
	m.total, m.left = m.total-int64(got), m.left-int64(got)
	return got, err
}

type lvfsCab struct {
	Cab
	firmware int
}

func sorted(found map[string]*lvfsCab) []Cab {
	list := make([]*lvfsCab, 0, len(found))
	for _, c := range found {
		slices.SortFunc(c.Images, func(a, b Image) int {
			return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.SHA256, b.SHA256))
		})
		list = append(list, c)
	}
	slices.SortFunc(list, func(a, b *lvfsCab) int {
		return cmp.Or(cmp.Compare(b.firmware, a.firmware), cmp.Compare(a.SHA256, b.SHA256))
	})
	out := make([]Cab, len(list))
	for i, c := range list {
		out[i] = c.Cab
	}
	return out
}

// add files a release under its package. firmware is the number LVFS gives to it.
func (r *lvfsRelease) add(found map[string]*lvfsCab, firmware string) error {
	img, err := r.image()
	if err != nil {
		return err
	}
	cab, err := r.cab()
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(firmware)
	if err != nil {
		return err
	}
	c := found[cab.SHA256]
	if c == nil {
		c = &lvfsCab{Cab: *cab, firmware: n}
		found[cab.SHA256] = c
	} else if c.URL != cab.URL || c.Bytes != cab.Bytes {
		return errors.New("the same package is described in two ways")
	}
	i := slices.IndexFunc(c.Images, func(o Image) bool { return o.SHA256 == img.SHA256 })
	switch {
	case len(found) > maxListed || len(c.Images) == maxListed:
		return errors.New("too many packages or images")
	case i < 0:
		c.Images = append(c.Images, *img)
	case c.Images[i].Previous && !img.Previous: // the current one comes under both names
		c.Images[i] = *img
	}
	return nil
}

func (r *lvfsRelease) image() (*Image, error) {
	s, err := sha256Of(r.Checksums, "content")
	if err != nil {
		return nil, err
	}
	if !plainName.MatchString(s.File) || !plainName.MatchString(r.Version) {
		return nil, fmt.Errorf("unexpected name %.100q or version %.100q", s.File, r.Version)
	}
	return &Image{SHA256: s.Value, File: s.File, Version: r.Version, Previous: strings.Contains(s.File, "_recovery")}, nil
}

func (r *lvfsRelease) cab() (*Cab, error) {
	if len(r.Artifacts) != 1 {
		return nil, fmt.Errorf("a release with %d packages", len(r.Artifacts))
	}
	a := r.Artifacts[0]
	s, err := sha256Of(a.Checksums, "")
	if err != nil {
		return nil, err
	}
	c := &Cab{SHA256: s.Value, URL: strings.TrimSpace(a.Location)}
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, err
	}
	name, ok := strings.CutPrefix(path.Base(u.Path), c.SHA256+"-")
	if u.Scheme != "https" || u.User != nil || !LVFSHost(u.Host) || u.RawQuery != "" || u.Fragment != "" ||
		!ok || !plainName.MatchString(name) || !strings.HasSuffix(name, ".cab") {
		return nil, fmt.Errorf("unexpected address %.200q", c.URL)
	}
	c.File = name
	for _, z := range a.Sizes {
		if z.Type == "download" {
			c.Bytes, _ = strconv.ParseInt(strings.TrimSpace(z.Bytes), 10, 64)
		}
	}
	if c.Bytes <= 0 || c.Bytes > maxCab {
		return nil, fmt.Errorf("unexpected size of %s: %d", c.File, c.Bytes)
	}
	return c, nil
}

// sha256Of finds the only SHA-256 of a target.
func sha256Of(list []lvfsSum, target string) (out lvfsSum, err error) {
	n := 0
	for _, s := range list {
		if s.Type == "sha256" && s.Target == target {
			out, n = s, n+1
		}
	}
	out.Value = strings.TrimSpace(out.Value)
	if n != 1 || !shaText.MatchString(out.Value) {
		return out, errors.New("it does not have one SHA-256")
	}
	return out, nil
}
