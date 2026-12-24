package origin

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"math/big"
	"slices"
	"sync"
	"testing"
	"time"
)

// p7Key is one for all, because making them is what takes time. p7Forger is of somebody
// who does not have it.
var p7Key, p7Forger = sync.OnceValue(p7NewKey), sync.OnceValue(p7NewKey)

func p7NewKey() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

// p7KeyOf is the one that goes with the public key of a certificate.
func p7KeyOf(c *x509.Certificate) *rsa.PrivateKey {
	if p7Forger().PublicKey.Equal(c.PublicKey) {
		return p7Forger()
	}
	return p7Key()
}

var (
	p7Data   = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 1}
	p7Other  = asn1.ObjectIdentifier{1, 2, 3, 4}
	p7SHA1   = asn1.ObjectIdentifier{1, 3, 14, 3, 2, 26}
	p7SHA256 = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 1}
	p7SHA384 = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 2}
	p7SHA512 = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 3}
	p7PSS    = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 10}
)

// p7Cert makes a certificate signed by parent, or by itself if it is nil.
func p7Cert(t *testing.T, name string, parent *x509.Certificate, change func(*x509.Certificate)) *x509.Certificate {
	t.Helper()
	c := &x509.Certificate{
		SerialNumber: big.NewInt(int64(len(name))), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
		PublicKey: &p7Key().PublicKey, BasicConstraintsValid: true,
	}
	if change != nil {
		change(c)
	}
	if parent == nil {
		parent = c
	}
	der, err := x509.CreateCertificate(rand.Reader, c, parent, c.PublicKey, p7KeyOf(parent))
	if err != nil {
		t.Fatal(err)
	}
	if c, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	return c
}

func p7CA(c *x509.Certificate) { c.IsCA, c.KeyUsage = true, x509.KeyUsageCertSign }

func p7Forged(c *x509.Certificate) { c.PublicKey = &p7Forger().PublicKey }

func p7DER(v any) []byte {
	b, err := asn1.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// p7Wrap puts a tag and a length before the parts.
func p7Wrap(tag byte, parts ...[]byte) []byte {
	return p7DER(asn1.RawValue{Class: int(tag >> 6), Tag: int(tag & 0x1f), IsCompound: tag&0x20 != 0, Bytes: bytes.Join(parts, nil)})
}

func p7Attr(o asn1.ObjectIdentifier, values ...[]byte) []byte {
	return p7Wrap(0x30, p7DER(o), p7Wrap(0x31, values...))
}

// p7Message is a SignedData to be made. What is left empty takes a sound value.
type p7Message struct {
	data     []byte // what is signed
	inside   bool   // it carries the data
	leaf     *x509.Certificate
	key      *rsa.PrivateKey     // the one of the leaf
	certs    []*x509.Certificate // in this order, the leaf included
	hashOID  asn1.ObjectIdentifier
	hash     crypto.Hash
	algOID   asn1.ObjectIdentifier
	attrs    [][]byte // the signed attributes
	unsigned [][]byte
	signers  int
	after    []byte
}

func p7Signed(at time.Time, digest []byte) [][]byte {
	return [][]byte{p7Attr(oidContentType, p7DER(p7Data)), p7Attr(oidSigningTime, p7DER(at.UTC())), p7Attr(oidDigest, p7DER(digest))}
}

func p7Sum(h crypto.Hash, b []byte) []byte {
	x := h.New()
	x.Write(b)
	return x.Sum(nil)
}

func (m p7Message) build(t *testing.T) []byte {
	t.Helper()
	if m.hash == 0 {
		m.hash = crypto.SHA256
	}
	if m.hashOID == nil {
		m.hashOID = p7SHA256
	}
	if m.algOID == nil {
		m.algOID = oidRSA
	}
	if m.attrs == nil {
		m.attrs = p7Signed(time.Now(), p7Sum(m.hash, m.data))
	}
	if m.certs == nil {
		m.certs = []*x509.Certificate{m.leaf}
	}
	if m.key == nil {
		m.key = p7KeyOf(m.leaf)
	}
	sig, err := rsa.SignPKCS1v15(nil, m.key, m.hash, p7Sum(m.hash, p7Wrap(0x31, m.attrs...)))
	if err != nil {
		t.Fatal(err)
	}
	null := []byte{5, 0}
	parts := [][]byte{p7DER(1), p7Wrap(0x30, m.leaf.RawIssuer, p7DER(m.leaf.SerialNumber)), p7Wrap(0x30, p7DER(m.hashOID), null)}
	if len(m.attrs) > 0 {
		parts = append(parts, p7Wrap(0xa0, m.attrs...))
	}
	parts = append(parts, p7Wrap(0x30, p7DER(m.algOID), null), p7DER(sig))
	if m.unsigned != nil {
		parts = append(parts, p7Wrap(0xa1, m.unsigned...))
	}
	signer := p7Wrap(0x30, parts...)
	content := p7DER(p7Data)
	if m.inside {
		content = append(content, p7Wrap(0xa0, p7DER(m.data))...)
	}
	var certs []byte
	for _, c := range m.certs {
		certs = append(certs, c.Raw...)
	}
	sd := p7Wrap(0x30, p7DER(1), p7Wrap(0x31, p7Wrap(0x30, p7DER(m.hashOID), null)), p7Wrap(0x30, content),
		p7Wrap(0xa0, certs), p7Wrap(0x31, bytes.Repeat(signer, max(m.signers, 1))))
	return append(p7Wrap(0x30, p7DER(oidSignedData), p7Wrap(0xa0, sd)), m.after...)
}

func p7Options(root *x509.Certificate) x509.VerifyOptions {
	o := x509.VerifyOptions{Roots: x509.NewCertPool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning}}
	o.Roots.AddCert(root)
	return o
}

func TestVerify(t *testing.T) {
	data, at := []byte("a catalogue"), time.Date(2026, 12, 24, 5, 48, 28, 0, time.UTC)
	ca := p7Cert(t, "CA", nil, p7CA)
	middle := p7Cert(t, "middle", ca, p7CA)
	leaf := p7Cert(t, "signer", ca, nil)
	deep := p7Cert(t, "deep signer", middle, nil)
	sum := p7Sum(crypto.SHA256, data)
	stamp := p7DER("a time stamp")
	for name, m := range map[string]p7Message{
		"SHA-256":            {leaf: leaf, attrs: p7Signed(at, sum)},
		"SHA-384":            {leaf: leaf, hash: crypto.SHA384, hashOID: p7SHA384, attrs: p7Signed(at, p7Sum(crypto.SHA384, data))},
		"SHA-512":            {leaf: leaf, hash: crypto.SHA512, hashOID: p7SHA512, attrs: p7Signed(at, p7Sum(crypto.SHA512, data))},
		"algorithm in full":  {leaf: leaf, algOID: asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 11}, attrs: p7Signed(at, sum)},
		"carries its data":   {leaf: leaf, inside: true, attrs: p7Signed(at, sum)},
		"leaf after another": {leaf: deep, certs: []*x509.Certificate{middle, leaf, deep}, attrs: p7Signed(at, sum)},
		"padded":             {leaf: leaf, attrs: p7Signed(at, sum), after: make([]byte, 7)},
		"unsigned attribute": {leaf: leaf, attrs: p7Signed(at, sum), unsigned: [][]byte{p7Attr(p7Other, stamp)}},
	} {
		t.Run(name, func(t *testing.T) {
			m.data = data
			detached := data
			if m.inside {
				detached = nil
			}
			s, err := verify(m.build(t), detached, p7Options(ca))
			if err != nil {
				t.Fatal(err)
			}
			if !s.leaf.Equal(m.leaf) || !s.at.Equal(at) || !s.contentType.Equal(p7Data) || !bytes.Equal(s.digest, p7Sum(s.hash, data)) || len(s.value) != 256 {
				t.Errorf("%+v", s)
			}
			if m.inside != (s.content != nil) || m.inside && !bytes.Equal(s.content, data) {
				t.Errorf("content %q", s.content)
			}
			got, err := s.attr(p7Other)
			if want := m.unsigned != nil; err != nil || want != (got != nil) || want && !bytes.Equal(got, stamp) {
				t.Errorf("attribute %x, %v", got, err)
			}
		})
	}
}

func TestVerifyRefuses(t *testing.T) {
	data := []byte("a catalogue")
	ca := p7Cert(t, "CA", nil, p7CA)
	leaf := p7Cert(t, "signer", ca, nil)
	forged := p7Cert(t, "CA", nil, func(c *x509.Certificate) { p7CA(c); p7Forged(c) })
	sum := p7Sum(crypto.SHA256, data)
	good := p7Signed(time.Now(), sum)
	huge := p7Cert(t, "huge", ca, func(c *x509.Certificate) {
		c.PublicKey = &rsa.PublicKey{N: new(big.Int).SetBit(big.NewInt(1), maxKeyBits, 1), E: 65537}
	})
	many := make([][]byte, maxAttrs+1)
	for i := range many {
		many[i] = p7Attr(asn1.ObjectIdentifier{1, 2, 3, i}, p7DER(i))
	}
	for name, c := range map[string]struct {
		m      p7Message
		change func(*x509.VerifyOptions)
		data   []byte
	}{
		"other data":            {m: p7Message{leaf: leaf, attrs: good}, data: []byte("a catalogua")},
		"no data at all":        {m: p7Message{leaf: leaf}, data: []byte{}},
		"empty digest":          {m: p7Message{leaf: leaf, attrs: p7Signed(time.Now(), []byte{})}},
		"no digest":             {m: p7Message{leaf: leaf, attrs: good[:2]}},
		"no attributes":         {m: p7Message{leaf: leaf, attrs: [][]byte{}}},
		"other content type":    {m: p7Message{leaf: leaf, attrs: [][]byte{p7Attr(oidContentType, p7DER(p7Other)), good[2]}}},
		"two dates":             {m: p7Message{leaf: leaf, attrs: append(good[:3:3], good[1])}},
		"a date that is not":    {m: p7Message{leaf: leaf, attrs: [][]byte{good[0], p7Attr(oidSigningTime, p7DER("x")), good[2]}}},
		"two digests in one":    {m: p7Message{leaf: leaf, attrs: [][]byte{good[0], p7Attr(oidDigest, p7DER(sum), p7DER(sum))}}},
		"too many attributes":   {m: p7Message{leaf: leaf, attrs: good, unsigned: many}},
		"two signers":           {m: p7Message{leaf: leaf, signers: 2}},
		"SHA-1":                 {m: p7Message{leaf: leaf, hash: crypto.SHA1, hashOID: p7SHA1}},
		"hash and name differ":  {m: p7Message{leaf: leaf, hashOID: p7SHA512}},
		"PSS":                   {m: p7Message{leaf: leaf, algOID: p7PSS}},
		"no certificate":        {m: p7Message{leaf: leaf, certs: []*x509.Certificate{ca}}},
		"huge key":              {m: p7Message{leaf: leaf, certs: []*x509.Certificate{leaf, huge}}},
		"signed by another key": {m: p7Message{leaf: leaf, key: p7Forger()}},
		"another CA":            {m: p7Message{leaf: p7Cert(t, "signer", p7Cert(t, "other CA", nil, p7CA), nil)}},
		"a CA of the same name": {m: p7Message{leaf: p7Cert(t, "signer", forged, p7Forged)}},
		"its own CA":            {m: p7Message{leaf: p7Cert(t, "signer", forged, p7Forged), certs: []*x509.Certificate{forged, p7Cert(t, "signer", forged, p7Forged)}}},
		"signs itself":          {m: p7Message{leaf: p7Cert(t, "alone", nil, nil)}},
		"another use":           {m: p7Message{leaf: p7Cert(t, "web", ca, func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth} })}},
		"expired":               {m: p7Message{leaf: leaf}, change: func(o *x509.VerifyOptions) { o.CurrentTime = time.Now().Add(2 * time.Hour) }},
		"no roots":              {m: p7Message{leaf: leaf}, change: func(o *x509.VerifyOptions) { o.Roots = nil }},
		"content of its own":    {m: p7Message{leaf: leaf, inside: true}},
		"something after it":    {m: p7Message{leaf: leaf, after: []byte{1}}},
		"too much after it":     {m: p7Message{leaf: leaf, after: make([]byte, 8)}},
		"a megabyte after it":   {m: p7Message{leaf: leaf, after: make([]byte, maxMessage)}},
		"too many certificates": {m: p7Message{leaf: leaf, certs: slices.Repeat([]*x509.Certificate{leaf}, maxCerts+1)}},
	} {
		t.Run(name, func(t *testing.T) {
			o := p7Options(ca)
			if c.change != nil {
				c.change(&o)
			}
			c.m.data = data
			if c.data == nil {
				c.data = data
			}
			if s, err := verify(c.m.build(t), c.data, o); err == nil {
				t.Errorf("accepted: %+v", s)
			}
		})
	}
	if _, err := verify(p7Message{leaf: leaf, data: data}.build(t), nil, p7Options(ca)); err == nil {
		t.Error("accepted without the data")
	}
}

// The time is the caller's: a certificate that has expired is good for what it signed
// before, if a time stamp says when that was.
func TestVerifyAtAnotherTime(t *testing.T) {
	then := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	ca := p7Cert(t, "CA", nil, func(c *x509.Certificate) { p7CA(c); c.NotBefore = then })
	leaf := p7Cert(t, "signer", ca, func(c *x509.Certificate) { c.NotBefore, c.NotAfter = then, then.AddDate(1, 0, 0) })
	m, err := parse(p7Message{leaf: leaf, data: []byte("x"), inside: true}.build(t))
	if err != nil {
		t.Fatal(err)
	}
	o := p7Options(ca)
	if _, err := m.verify(nil, o); err == nil {
		t.Error("accepted now")
	}
	o.CurrentTime = then.AddDate(0, 6, 0)
	if _, err := m.verify(nil, o); err != nil {
		t.Error(err)
	}
}

// Damaged messages must give an error, or say the same as the good one.
func TestVerifyDamaged(t *testing.T) {
	data := []byte("a catalogue")
	ca := p7Cert(t, "CA", nil, p7CA)
	good := p7Message{leaf: p7Cert(t, "signer", ca, nil), data: data, inside: true, unsigned: [][]byte{p7Attr(p7Other, p7DER(1))}}.build(t)
	o := p7Options(ca)
	want, err := verify(good, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	for n := range good {
		if _, err := verify(good[:n], nil, o); err == nil {
			t.Fatalf("accepted with %d of %d bytes", n, len(good))
		}
		for _, x := range []byte{0x01, 0x80, 0xff} {
			bad := bytes.Clone(good)
			bad[n] ^= x
			s, err := verify(bad, nil, o)
			if err == nil && (!bytes.Equal(s.content, want.content) || !s.at.Equal(want.at) || !bytes.Equal(s.digest, want.digest) || !bytes.Equal(s.value, want.value) || !s.leaf.Equal(want.leaf)) {
				t.Fatalf("byte %d changed by %#x: accepted with another meaning", n, x)
			}
		}
	}
}
