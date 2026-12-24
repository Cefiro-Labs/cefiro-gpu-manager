package origin

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Where the fixture has its headers.
const (
	peAt       = 0x80
	peOptional = peAt + 24
	peEntry    = peOptional + 112 + 4*8
	peBody     = 3000
)

// program is a Windows program without its signature, and its Authenticode digest worked
// out by hand.
func program(size uint32) (b []byte, sum [32]byte) {
	le := binary.LittleEndian
	b = make([]byte, peBody)
	for i := peOptional + 240; i < len(b); i++ {
		b[i] = byte(i * 7)
	}
	copy(b, "MZ")
	le.PutUint32(b[0x3c:], peAt)
	copy(b[peAt:], "PE\x00\x00")
	le.PutUint16(b[peAt+20:], 240)
	le.PutUint16(b[peOptional:], 0x20b)
	le.PutUint32(b[peOptional+64:], 0xc0ffee) // the checksum
	le.PutUint32(b[peOptional+108:], 16)
	le.PutUint32(b[peEntry:], peBody)
	le.PutUint32(b[peEntry+4:], size)
	return b, sha256.Sum256(slices.Concat(b[:peOptional+64], b[peOptional+68:peEntry], b[peEntry+8:]))
}

// signing is how a program gets signed. What is left empty takes a sound value.
type signing struct {
	leaf, stamper *x509.Certificate
	key           *rsa.PrivateKey
	at            time.Time
	digest        []byte
	hash, image   asn1.ObjectIdentifier
	kind          asn1.ObjectIdentifier
	stampFor      []byte
	noStamp       bool
}

type authority struct{ code, middle, leaf, stamp, stamper *x509.Certificate }

var signedAt = time.Date(2026, 6, 11, 10, 0, 0, 0, time.UTC)

func years(c *x509.Certificate) {
	c.NotBefore, c.NotAfter = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2045, 1, 1, 0, 0, 0, 0, time.UTC)
}

// intelCert is valid during half of 2026 only, as a real one that has expired.
func intelCert(c *x509.Certificate) {
	c.Subject = pkix.Name{CommonName: "Intel Corporation", Organization: []string{"Intel Corporation"}, Country: []string{"US"}}
	c.NotBefore, c.NotAfter = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
}

func root(c *x509.Certificate) { p7CA(c); years(c); c.ExtKeyUsage = nil }

func stamper(c *x509.Certificate) {
	years(c)
	c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageTimeStamping}
}

// authorities stand in for Sectigo during a test, which cannot be parallel.
func authorities(t *testing.T) (a authority) {
	t.Helper()
	a.code, a.stamp = p7Cert(t, "code root", nil, root), p7Cert(t, "stamping root", nil, root)
	a.middle = p7Cert(t, "code signing", a.code, root)
	a.leaf, a.stamper = p7Cert(t, "Intel", a.middle, intelCert), p7Cert(t, "stamper", a.stamp, stamper)
	code, stamp := codeRoots, stampRoots
	t.Cleanup(func() { codeRoots, stampRoots = code, stamp })
	codeRoots, stampRoots = rootPool(a.code.Raw), rootPool(a.stamp.Raw)
	return a
}

// carried is a SignedData with its content. unsigned makes its unsigned attributes from the
// signature.
func carried(kind asn1.ObjectIdentifier, content []byte, key *rsa.PrivateKey, unsigned func(sig []byte) []byte, certs ...*x509.Certificate) []byte {
	var v asn1.RawValue
	if _, err := asn1.Unmarshal(content, &v); err != nil {
		panic(err)
	}
	attrs := [][]byte{p7Attr(oidContentType, p7DER(kind)), p7Attr(oidDigest, p7DER(p7Sum(crypto.SHA256, v.Bytes)))}
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, p7Sum(crypto.SHA256, p7Wrap(0x31, attrs...)))
	if err != nil {
		panic(err)
	}
	var raw []byte
	for _, c := range certs {
		raw = append(raw, c.Raw...)
	}
	sha := p7Wrap(0x30, p7DER(p7SHA256))
	signer := p7Wrap(0x30, p7DER(1), p7Wrap(0x30, certs[0].RawIssuer, p7DER(certs[0].SerialNumber)), sha,
		p7Wrap(0xa0, attrs...), p7Wrap(0x30, p7DER(oidRSA)), p7DER(sig), p7Wrap(0xa1, unsigned(sig)))
	sd := p7Wrap(0x30, p7DER(1), p7Wrap(0x31, sha), p7Wrap(0x30, p7DER(kind), p7Wrap(0xa0, content)), p7Wrap(0xa0, raw), p7Wrap(0x31, signer))
	return p7Wrap(0x30, p7DER(oidSignedData), p7Wrap(0xa0, sd))
}

// sign gives the whole program, signed.
func (a authority) sign(s signing) []byte {
	or := func(v *asn1.ObjectIdentifier, sound asn1.ObjectIdentifier) {
		if *v == nil {
			*v = sound
		}
	}
	or(&s.hash, p7SHA256)
	or(&s.image, oidPEImage)
	or(&s.kind, oidIndirectData)
	if s.leaf == nil {
		s.leaf = a.leaf
	}
	if s.stamper == nil {
		s.stamper = a.stamper
	}
	if s.key == nil {
		s.key = p7Key()
	}
	if s.at.IsZero() {
		s.at = signedAt
	}
	_, sum := program(0)
	if s.digest == nil {
		s.digest = sum[:]
	}
	content := p7Wrap(0x30, p7Wrap(0x30, p7DER(s.image), p7Wrap(0x30)), p7Wrap(0x30, p7Wrap(0x30, p7DER(s.hash)), p7DER(s.digest)))
	der := carried(s.kind, content, s.key, func(sig []byte) []byte {
		if s.noStamp {
			return nil
		}
		if s.stampFor != nil {
			sig = s.stampFor
		}
		info := p7Wrap(0x30, p7DER(1), p7DER(p7Other), p7Wrap(0x30, p7Wrap(0x30, p7DER(p7SHA256)), p7DER(p7Sum(crypto.SHA256, sig))),
			p7DER(7), p7Wrap(0x18, []byte(s.at.Format("20060102150405Z"))), p7DER(true))
		return p7Attr(oidStamp, carried(oidStampInfo, p7DER(info), p7KeyOf(s.stamper), func([]byte) []byte { return nil }, s.stamper))
	}, s.leaf, a.middle)
	return attach(der)
}

// attach puts a PKCS#7 at the end of the program.
func attach(der []byte) []byte {
	table := make([]byte, (8+len(der)+7)/8*8)
	binary.LittleEndian.PutUint32(table, uint32(len(table)))
	copy(table[4:], "\x00\x02\x02\x00")
	copy(table[8:], der)
	b, _ := program(uint32(len(table)))
	return append(b, table...)
}

func readBytes(b []byte) (*Signature, *asked, error) {
	a := &asked{b: b}
	s, err := ReadSignature(context.Background(), int64(len(b)), a.get)
	return s, a, err
}

func TestSignature(t *testing.T) {
	a := authorities(t)
	b := a.sign(signing{})
	_, sum := program(0)
	s, from, err := readBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	if s.Digest != sum || !s.At.Equal(signedAt) || !strings.Contains(s.Signer, "O=Intel Corporation") {
		t.Errorf("%x %v %s", s.Digest, s.At, s.Signer)
	}
	if from.calls != 2 || from.read > 8000 {
		t.Errorf("%d calls, %d bytes", from.calls, from.read)
	}
	if got, err := Digest(bytes.NewReader(b), int64(len(b))); got != sum || err != nil {
		t.Errorf("digest %x, %v", got, err)
	}

	change := func(at int) []byte { c := bytes.Clone(b); c[at] ^= 1; return c }
	for _, c := range []struct {
		name string
		b    []byte
		ok   bool
	}{
		{"the same", b, true},
		{"another checksum", change(peOptional + 64), true}, // Windows does not sign it either
		{"a changed header", change(peAt + 8), false},
		{"a changed byte", change(peBody / 2), false},
		{"the last byte of the program", change(peBody - 1), false},
		{"the pointer to the signature", change(peEntry), false},
		{"the signature", change(len(b) - 100), false},
		{"signed again", a.sign(signing{at: signedAt.Add(time.Hour)}), false},
		{"something after", append(bytes.Clone(b), make([]byte, 8)...), false},
		{"cut", b[:len(b)-8], false},
		{"not a program", []byte("<html>"), false},
		{"empty", nil, false},
	} {
		err := s.Check(bytes.NewReader(c.b), int64(len(c.b)))
		if c.ok != (err == nil) || !c.ok && !errors.Is(err, errOther) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// get gave a piece of b itself, which changes now.
	b[len(b)-100] ^= 1
	if err := s.Check(bytes.NewReader(b), int64(len(b))); !errors.Is(err, errOther) {
		t.Errorf("changed in place: %v", err)
	}
	b[len(b)-100] ^= 1
	// A disk that fails is not a file that somebody changed.
	if err := s.Check(bytes.NewReader(b[:2000]), int64(len(b))); err == nil || errors.Is(err, errOther) {
		t.Errorf("short read: %v", err)
	}
}

func TestSignatureRefused(t *testing.T) {
	a := authorities(t)
	named := func(change func(*pkix.Name)) *x509.Certificate {
		return p7Cert(t, "Intel", a.middle, func(c *x509.Certificate) { intelCert(c); change(&c.Subject) })
	}
	for _, c := range []struct {
		name, why string
		s         signing
	}{
		{"another company", "signed by", signing{leaf: named(func(n *pkix.Name) { n.Organization[0] = "Intel Corporation Ltd" })}},
		{"only the name", "signed by", signing{leaf: named(func(n *pkix.Name) { n.Organization = nil })}},
		{"another country", "signed by", signing{leaf: named(func(n *pkix.Name) { n.Country[0] = "ES" })}},
		{"two companies", "signed by", signing{leaf: named(func(n *pkix.Name) { n.Organization = append(n.Organization, "Other") })}},
		{"another root", "unknown authority", signing{leaf: p7Cert(t, "Intel", a.stamp, intelCert)}},
		{"signed by itself", "unknown authority", signing{leaf: p7Cert(t, "Intel", nil, intelCert)}},
		{"a certificate for webs", "key usage", signing{leaf: p7Cert(t, "Intel", a.middle, func(c *x509.Certificate) {
			intelCert(c)
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		})}},
		{"another key", "verification error", signing{key: p7Forger()}},
		{"signed after it expired", "expired", signing{at: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)}},
		{"no time stamp", "no time stamp", signing{noStamp: true}},
		{"a stamp of another", "another signature", signing{stampFor: []byte("another signature")}},
		{"a stamp of nobody", "time stamp: x509: certificate signed by unknown", signing{stamper: p7Cert(t, "stamper", nil, stamper)}},
		{"a stamp of Intel", "time stamp: x509: certificate specifies an incompatible key usage", signing{stamper: p7Cert(t, "stamper", a.stamp, intelCert)}},
		{"not of a program", errPE.Error(), signing{image: p7Other}},
		{"another content", errPE.Error(), signing{kind: p7Other}},
		{"a weak digest", errPE.Error(), signing{hash: p7SHA1, digest: make([]byte, 20)}},
		{"a short digest", errPE.Error(), signing{digest: make([]byte, 31)}},
	} {
		if got, _, err := readBytes(a.sign(c.s)); got != nil || !errors.Is(err, errNotIntel) || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v %v", c.name, got, err)
		}
	}
	good := a.sign(signing{})
	for name, b := range map[string][]byte{
		"empty": nil, "a page": []byte("<html>Request blocked</html>"), "no signature": func() []byte { b, _ := program(0); return b }(),
		"something after": append(bytes.Clone(good), 0), "cut": good[:len(good)-1],
	} {
		if got, _, err := readBytes(b); got != nil || !errors.Is(err, errPE) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	down := errors.New("down")
	for n := range int64(2) {
		from := asked{b: good}
		_, err := ReadSignature(context.Background(), int64(len(good)), func(ctx context.Context, off, size int64) ([]byte, error) {
			if from.calls == n {
				return nil, down
			}
			return from.get(ctx, off, size)
		})
		if !errors.Is(err, down) || errors.Is(err, errNotIntel) {
			t.Errorf("fails in call %d: %v", n, err)
		}
	}
	// The real roots must not accept what these ones signed.
	codeRoots, stampRoots = rootPool(sectigoCode), rootPool(sectigoStamp)
	if got, _, err := readBytes(good); got != nil || !errors.Is(err, errNotIntel) {
		t.Errorf("with Sectigo's roots: %v %v", got, err)
	}
}

func TestSignatureDamaged(t *testing.T) {
	a := authorities(t)
	good := a.sign(signing{})
	want, _, err := readBytes(good)
	if err != nil {
		t.Fatal(err)
	}
	try := func(b []byte) {
		s, _, err := readBytes(b)
		// Some bytes are signed by nobody, such as the versions: they cannot change the rest.
		if err == nil && (s.Digest != want.Digest || !s.At.Equal(want.At) || s.Signer != want.Signer) {
			t.Errorf("accepted with other data: %+v", s)
		}
	}
	for i := 0; i < len(good); i++ {
		if i >= peEntry+8 && i < peBody {
			continue // the program itself is not read
		}
		bad := bytes.Clone(good)
		bad[i] ^= 0x15
		try(bad)
		try(good[:i])
	}
	der := good[peBody+8:]
	for i := range der {
		try(attach(der[:i]))
	}
}

func TestSectigoRoots(t *testing.T) {
	t.Parallel()
	for sum, der := range map[string][]byte{
		"7e76260ae69a55d3f060b0fd18b2a8c01443c87b60791030c9fa0b0585101a38": sectigoCode,
		"4941b001b8a97e961b7817c9d9e960ec4b056bfc915a8c1aabf6ef6b3ac046a5": sectigoStamp,
	} {
		if got := sha256.Sum256(der); hex.EncodeToString(got[:]) != sum {
			t.Errorf("%x is not %s", got, sum)
		}
	}
}
