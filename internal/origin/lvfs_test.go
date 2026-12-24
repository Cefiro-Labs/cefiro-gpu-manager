package origin

import (
	"bytes"
	"compress/gzip"
	"crypto"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// signedBy makes a .jcat the way LVFS does, with what it adds at the end.
func signedBy(t *testing.T, name string, blobs ...[]byte) []byte {
	t.Helper()
	list := []map[string]any{{"Kind": 1, "Data": "00"}}
	for _, b := range blobs {
		list = append(list, map[string]any{"Kind": 3, "Flags": 1, "Data": string(pem.EncodeToMemory(&pem.Block{Type: "PKCS7", Bytes: b}))})
	}
	text, err := json.Marshal(map[string]any{"JcatVersionMinor": 1, "Items": []any{map[string]any{"Id": name, "AliasIds": []string{"firmware.xml.zst"}, "Blobs": list}}})
	if err != nil {
		t.Fatal(err)
	}
	return append(gzipped(text), "IHATECDN"...)
}

func gzipped(b []byte) []byte {
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	w.Write(b)
	w.Close()
	return out.Bytes()
}

func TestCatalogue(t *testing.T) {
	const name = "firmware-09301-stable.xml.zst"
	if got, err := Catalogue(signedBy(t, name)); got != name || err != nil {
		t.Errorf("%q, %v", got, err)
	}
	for _, bad := range []string{"", "firmware.xml.zst", "firmware-1-stable.xml.zst", "firmware-09301-testing.xml.zst", "../firmware-09301-stable.xml.zst",
		"firmware-09301-stable.xml.zst\n", "firmware-09301-stable.xml.zst?x", "firmware-09301-stable.xml.gz", "FIRMWARE-09301-stable.xml.zst"} {
		if got, err := Catalogue(signedBy(t, bad)); got != "" || !errors.Is(err, ErrFormat) {
			t.Errorf("%q: %q, %v", bad, got, err)
		}
	}
	for what, b := range map[string][]byte{
		"nothing": nil, "a web page": []byte("<html>"), "a page inside": gzipped([]byte("<html>")), "a bomb": gzipped(make([]byte, 2*maxJcat)),
	} {
		if _, err := Catalogue(b); err == nil || errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestVerifyCatalogue(t *testing.T) {
	const name = "firmware-09301-stable.xml.zst"
	ca := p7Cert(t, "CA", nil, p7CA)
	defer func(p *x509.CertPool) { lvfsRoots = p }(lvfsRoots)
	lvfsRoots = x509.NewCertPool()
	lvfsRoots.AddCert(ca)

	data, at := []byte("a catalogue"), time.Date(2026, 12, 24, 5, 48, 28, 0, time.UTC)
	leaf, sum := p7Cert(t, "signer", ca, nil), p7Sum(crypto.SHA256, data)
	good := p7Message{leaf: leaf, data: data, attrs: p7Signed(at, sum)}.build(t)
	empty := p7Message{leaf: leaf, data: data, attrs: p7Signed(at, []byte{})}.build(t) // the post-quantum one is like this
	undated := p7Message{leaf: leaf, data: data, attrs: [][]byte{p7Attr(oidContentType, p7DER(p7Data)), p7Attr(oidDigest, p7DER(sum))}}.build(t)
	stranger := p7Message{leaf: p7Cert(t, "stranger", nil, nil), data: data}.build(t)

	for what, c := range map[string]struct {
		jcat, data []byte
		ok         bool
	}{
		"good":                    {signedBy(t, name, good), data, true},
		"good after a bad one":    {signedBy(t, name, empty, []byte("x"), good), data, true},
		"altered":                 {signedBy(t, name, good), []byte("a catalogua"), false},
		"no catalogue":            {signedBy(t, name, good), nil, false},
		"empty digest":            {signedBy(t, name, empty), data, false},
		"no date":                 {signedBy(t, name, undated), data, false},
		"another signer":          {signedBy(t, name, stranger), data, false},
		"no signature":            {signedBy(t, name), data, false},
		"too many bad signatures": {signedBy(t, name, append(slices.Repeat([][]byte{{1}}, maxBlobs), good)...), data, false},
	} {
		got, err := VerifyCatalogue(c.jcat, c.data)
		if c.ok != (err == nil) || c.ok && !got.Equal(at) || !c.ok && !got.IsZero() {
			t.Errorf("%s: %v, %v", what, got, err)
		}
	}

	jcat := signedBy(t, name, good)
	for n := range jcat {
		if n < len(jcat)-len("IHATECDN") {
			if _, err := VerifyCatalogue(jcat[:n], data); err == nil {
				t.Fatalf("accepted with %d of %d bytes", n, len(jcat))
			}
		}
		bad := bytes.Clone(jcat)
		bad[n] ^= 0x55
		if got, err := VerifyCatalogue(bad, data); err == nil && !got.Equal(at) {
			t.Fatalf("byte %d changed: signed at %v", n, got)
		}
	}
}

// The date of a cabinet is that of its first signature that holds, whatever file it is for.
func TestSigned(t *testing.T) {
	ca := p7Cert(t, "CA", nil, p7CA)
	defer func(p *x509.CertPool) { lvfsRoots = p }(lvfsRoots)
	lvfsRoots = x509.NewCertPool()
	lvfsRoots.AddCert(ca)
	leaf := p7Cert(t, "signer", ca, nil)
	first := time.Date(2026, 6, 11, 16, 38, 47, 0, time.UTC)
	sign := func(data string, at time.Time) []byte {
		return p7Message{leaf: leaf, data: []byte(data), attrs: p7Signed(at, p7Sum(crypto.SHA256, []byte(data)))}.build(t)
	}
	jcat := signedBy(t, "bmg.bin", sign("another", first.Add(-time.Hour)), sign("image", first.Add(time.Hour)), sign("image", first))
	if at, err := Signed(jcat, map[string][]byte{"bmg.bin": []byte("image"), "README.txt": []byte("x")}); err != nil || !at.Equal(first) {
		t.Errorf("%v, %v", at, err)
	}
	for what, files := range map[string]map[string][]byte{"altered": {"bmg.bin": []byte("imagf")}, "under another name": {"other.bin": []byte("image")}, "empty": {"bmg.bin": nil}, "nothing": nil} {
		if at, err := Signed(jcat, files); err == nil || !at.IsZero() {
			t.Errorf("%s: %v", what, at)
		}
	}
	if _, err := Signed([]byte("<html>"), nil); err == nil {
		t.Error("a web page")
	}
}

func TestEmbeddedCA(t *testing.T) {
	p, _ := pem.Decode(lvfsCA)
	if p == nil {
		t.Fatal("no certificate")
	}
	c, err := x509.ParseCertificate(p.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", p7Sum(crypto.SHA256, c.Raw)); got != "c4dee98e36f76a4b2e586fb07c802b96651a25cc50990e20cf70c000c43d39e4" || !c.IsCA {
		t.Errorf("%s: %s", c.Subject, got)
	}
	if _, err := c.Verify(x509.VerifyOptions{Roots: lvfsRoots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning}}); err != nil {
		t.Error(err)
	}
}

func TestLVFSHost(t *testing.T) {
	for host, want := range map[string]bool{
		"fwupd.org": true, "cdn.fwupd.org": true, "R2.fwupd.org": true,
		"": false, "notfwupd.org": false, "fwupd.org.example.com": false, "fwupd.org:8443": false, "example.com": false,
	} {
		if LVFSHost(host) != want {
			t.Error(host)
		}
	}
}

const (
	b50FWCode = "2ed103ab-1ef4-577e-be9e-2b3071d9de6d"
	oldCab    = "1111111111111111111111111111111111111111111111111111111111111111"
	newCab    = "2222222222222222222222222222222222222222222222222222222222222222"
)

func image(n int) string { return fmt.Sprintf("%064x", n) }

func release(cab, file, version, sha string) string {
	return `<release version="` + version + `" timestamp="1"><location>x.cab</location><checksum type="sha1" filename="` + file + `" target="content">00</checksum>` +
		`<checksum type="sha256" filename="` + file + `" target="content">` + sha + `</checksum><description><p>Text &amp; more</p></description>` +
		`<artifacts><artifact type="binary"><location>https://fwupd.org/downloads/` + cab + `-intel-arc-bmg.cab</location><filename>intel-arc-bmg.cab</filename>` +
		`<checksum type="sha1">00</checksum><checksum type="sha256">` + cab + `</checksum><size type="installed">9</size><size type="download">1234</size></artifact></artifacts></release>`
}

func lvfsPart(firmware, id, guid, protocol string, releases ...string) string {
	return `<component id="` + firmware + `" type="firmware"><id>` + id + `</id><provides><firmware type="flashed">` + guid + `</firmware></provides>` +
		`<custom><value key="LVFS::VersionFormat">pair</value><value key="LVFS::UpdateProtocol">` + protocol + `</value></custom><releases>` + strings.Join(releases, "") + `</releases></component>`
}

// lvfsXML is a catalogue with these components among those of other makers.
func lvfsXML(parts ...string) string {
	return `<?xml version='1.0' encoding='utf-8'?><components origin="lvfs">` + strings.Repeat(`<component id="7" type="firmware"/>`, minComponents-1) +
		strings.Join(parts, "\n") + `<component type="generic"><releases><release/></releases></component></components>`
}

const (
	arcB  = "com.intel.arc.b50.intel.ibc.fwdata.update.firmware"
	arcA  = "com.intel.arc.a770.fwcode.firmware"
	gsc   = "com.intel.gsc"
	other = "00000000-0000-5000-8000-000000000000"
)

func TestCabs(t *testing.T) {
	got, err := Cabs(strings.NewReader(lvfsXML(
		lvfsPart("100", arcB, other, gsc,
			release(oldCab, "b.bin", "203.39", image(1)), release(newCab, "b_recovery.bin", "203.39", image(1)), release(newCab, "b.bin", "203.41", image(2))),
		// The same image under both names, in either order: it is the current one.
		lvfsPart("100", "a.new.name", strings.ToUpper(b50FWCode), gsc,
			release(newCab, "a_recovery.bin", "21.1182", image(3)), release(newCab, "a.bin", "21.1182", image(3)), release(newCab, "a_recovery.bin", "21.1182", image(3))),
		// Another family, alone and in a package that is ours.
		lvfsPart("100", arcA, other, gsc, release(image(9), "c.bin", "1.2", image(4)), release(newCab, "c.bin", "1.2", image(4))),
		lvfsPart("100", arcB, b50FWCode, "org.uefi.capsule", release(image(8), "d.bin", "1.2", image(5))),
	)))
	if err != nil {
		t.Fatal(err)
	}
	want := []Cab{
		{SHA256: oldCab, URL: "https://fwupd.org/downloads/" + oldCab + "-intel-arc-bmg.cab", File: "intel-arc-bmg.cab", Bytes: 1234,
			Images: []Image{{image(1), "b.bin", "203.39", false}}},
		{SHA256: newCab, URL: "https://fwupd.org/downloads/" + newCab + "-intel-arc-bmg.cab", File: "intel-arc-bmg.cab", Bytes: 1234,
			Images: []Image{{image(3), "a.bin", "21.1182", false}, {image(2), "b.bin", "203.41", false}, {image(1), "b_recovery.bin", "203.39", true}}},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

// The newest package comes first, whatever the order in the catalogue.
func TestCabsOrder(t *testing.T) {
	a := lvfsPart("99", arcB, other, gsc, release(oldCab, "b.bin", "203.39", image(1)))
	b := lvfsPart("100", arcB, other, gsc, release(newCab, "b.bin", "203.41", image(2)))
	for _, parts := range [][]string{{a, b}, {b, a}} {
		got, err := Cabs(strings.NewReader(lvfsXML(parts...)))
		if err != nil || len(got) != 2 || got[0].SHA256 != newCab {
			t.Errorf("%v, %v", got, err)
		}
	}
}

func TestCabsMirror(t *testing.T) {
	x := lvfsXML(lvfsPart("1", arcB, other, gsc, strings.ReplaceAll(release(newCab, "b.bin", "203.41", image(2)), "https://fwupd.org/downloads/", "https://r2.fwupd.org/lvfs-prod/")))
	if got, err := Cabs(strings.NewReader(x)); err != nil || got[0].URL != "https://r2.fwupd.org/lvfs-prod/"+newCab+"-intel-arc-bmg.cab" {
		t.Errorf("%v, %v", got, err)
	}
}

func TestCabsFormat(t *testing.T) {
	good := lvfsXML(lvfsPart("1", arcB, other, gsc, release(newCab, "b.bin", "203.41", image(2))))
	if _, err := Cabs(strings.NewReader(good)); err != nil {
		t.Fatal(err)
	}
	const address = "https://fwupd.org/downloads/" + newCab + "-intel-arc-bmg.cab"
	for what, c := range map[string][2]string{
		"few components":       {strings.Repeat(`<component id="7" type="firmware"/>`, 2), ""},
		"none for these cards": {gsc, "com.intel.other"},
		"not firmware":         {`<component id="1" type="firmware">`, `<component id="1" type="generic">`},
		"plain http":           {"https:", "http:"},
		"another host":         {"https://fwupd.org/", "https://fwupd.org.example.com/"},
		"another port":         {"https://fwupd.org/", "https://fwupd.org:8443/"},
		"a user":               {"https://fwupd.org/", "https://a@fwupd.org/"},
		"no host":              {"https://fwupd.org/", "/"},
		"a query":              {address, "https://fwupd.org/x?" + address},
		"a fragment":           {address, address + "#x.cab"},
		"another hash":         {address, strings.Replace(address, "2222", "2223", 1)},
		"a path in the name":   {newCab + "-intel-arc-bmg.cab</location>", newCab + "-..%2f..%2fx.cab</location>"},
		"not a cab":            {"-intel-arc-bmg.cab</location>", "-intel-arc-bmg.exe</location>"},
		"no package hash":      {`<checksum type="sha256">` + newCab, `<checksum type="sha512">` + newCab},
		"no size":              {`<size type="download">`, `<size type="x">`},
		"size of zero":         {">1234<", ">0<"},
		"size below zero":      {">1234<", ">-5<"},
		"size too large":       {">1234<", ">67108865<"},
		"size past an int64":   {">1234<", ">99999999999999999999<"},
		"no image hash":        {`filename="b.bin" target="content">` + image(2), `filename="b.bin" target="content">` + image(2)[1:]},
		"two image hashes":     {`<checksum type="sha1" filename="b.bin"`, `<checksum type="sha256" filename="b.bin"`},
		"a path in the image":  {`filename="b.bin"`, `filename="../b.bin"`},
		"no image name":        {`filename="b.bin"`, ``},
		"markup in a version":  {`version="203.41"`, `version="&lt;b&gt;"`},
		"no version":           {`version="203.41"`, ``},
		"no number":            {`<component id="1" type`, `<component id="x" type`},
		"no package":           {"artifacts>", "other>"},
		"two packages":         {`<artifacts>`, `<artifacts><artifact/>`},
		"two descriptions":     {`</releases></component>`, strings.Replace(release(newCab, "c.bin", "1.2", image(3)), "1234", "1235", 1) + `</releases></component>`},
	} {
		bad := strings.ReplaceAll(good, c[0], c[1])
		if bad == good {
			t.Errorf("%s: the test changes nothing", what)
		}
		if got, err := Cabs(strings.NewReader(bad)); got != nil || !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v, %v", what, got, err)
		}
	}
}

func TestCabsTooMany(t *testing.T) {
	var images, cabs strings.Builder
	for i := range maxListed + 1 {
		images.WriteString(release(newCab, "b.bin", "203.41", image(i)))
		cabs.WriteString(release(image(i), "b.bin", "203.41", image(1)))
	}
	for _, s := range []string{images.String(), cabs.String()} {
		// In several components, because each has a size limit of its own.
		var parts []string
		for r := range slices.Chunk(strings.SplitAfter(s, "</release>"), 500) {
			parts = append(parts, lvfsPart("1", arcB, other, gsc, r...))
		}
		if got, err := Cabs(strings.NewReader(lvfsXML(parts...))); got != nil || !errors.Is(err, ErrFormat) {
			t.Errorf("%d, %v", len(got), err)
		}
	}
}

func TestCabsDamaged(t *testing.T) {
	part := lvfsPart("1", arcB, other, gsc, release(newCab, "b.bin", "203.41", image(2)))
	good := lvfsXML(part)
	from := strings.Index(good, part)
	for n := from; n < len(good); n += 7 {
		if got, err := Cabs(strings.NewReader(good[:n])); got != nil || err == nil || errors.Is(err, ErrFormat) {
			t.Fatalf("cut at %d: %v, %v", n, got, err)
		}
		bad := []byte(good)
		bad[n] ^= 0x15
		Cabs(bytes.NewReader(bad))
	}
	for what, x := range map[string]string{
		"a component without an end": lvfsXML(part, `<component id="2">`+strings.Repeat("x", maxComponent+8192)+`</component>`),
		"something else in between":  lvfsXML(part, strings.Repeat("<x>", maxComponent/3+8192)),
		"deep inside a component":    lvfsXML(part, `<component id="2">`+strings.Repeat("<x>", 20000)),
	} {
		if got, err := Cabs(strings.NewReader(x)); got != nil || err == nil || errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v, %v", what, got, err)
		}
	}
}

func TestMeter(t *testing.T) {
	b := make([]byte, 10)
	m := &meter{r: strings.NewReader("0123456789"), total: 6, left: 4}
	if n, err := m.Read(b); n != 4 || err != nil {
		t.Error(n, err)
	}
	if n, err := m.Read(b); n != 0 || err == nil {
		t.Error("past a component:", n, err)
	}
	m.left = 4
	if n, err := m.Read(b); n != 2 || err != nil {
		t.Error(n, err)
	}
	if n, err := m.Read(b); n != 0 || err == nil {
		t.Error("past the end:", n, err)
	}
}
