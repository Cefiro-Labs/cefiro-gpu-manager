package origin

import (
	"bytes"
	"context"
	"crypto"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/asn1"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"
	"time"

	"cefiro-gpu-manager/internal/i18n"
)

// Sectigo's roots, which Intel's certificates descend from. The bundles of a Linux
// system do not have them: those are for web sites.
var (
	//go:embed roots/sectigo-code.crt
	sectigoCode []byte
	//go:embed roots/sectigo-stamp.crt
	sectigoStamp []byte

	codeRoots, stampRoots = rootPool(sectigoCode), rootPool(sectigoStamp)
)

func rootPool(der []byte) *x509.CertPool {
	c, err := x509.ParseCertificate(der)
	if err != nil {
		panic(err) // it is part of the program
	}
	p := x509.NewCertPool()
	p.AddCert(c)
	return p
}

var (
	oidIndirectData = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 311, 2, 1, 4}
	oidPEImage      = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 311, 2, 1, 15}
	oidStamp        = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 311, 3, 3, 1}
	oidStampInfo    = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 16, 1, 4}
)

const (
	maxHead  = 4 << 10
	maxTable = 64 << 10 // Intel's are 10 KB
)

var (
	errPE = i18n.Err(
		"El archivo no es un programa de Windows firmado, o no está tal como se publicó.",
		"The file is not a signed Windows program, or it is not as it was published.")
	errNotIntel = i18n.Err(
		"No se ha podido confirmar que el instalador sea de Intel.",
		"It could not be confirmed that the installer comes from Intel.")
	errOther = i18n.Err(
		"El archivo descargado no es el que firmó Intel: está dañado o alguien lo ha cambiado.",
		"The downloaded file is not the one that Intel signed: it is damaged or somebody changed it.")
)

// Signature is what Intel signed of an installer.
type Signature struct {
	Digest [32]byte  // the Authenticode digest of the file, which is not its SHA-256
	At     time.Time // when it was signed, according to the time stamp
	Signer string    // the subject of the certificate
	layout layout
	table  []byte
}

// ReadSignature reads the signature of an installer with two small ranges, without
// downloading it, and verifies it: that it descends from Sectigo's code signing root, that
// the certificate was valid at the time of its time stamp, which is verified as well, and
// that it is Intel's. Nothing is said yet of the file itself: that is for Check.
//
// An error of get comes back wrapped. Any other means that it could not be proved that the
// installer is Intel's. A certificate that was revoked is not noticed.
func ReadSignature(ctx context.Context, size int64, get Range) (*Signature, error) {
	if size <= 0 {
		return nil, errPE
	}
	head, err := exactly(ctx, get, 0, min(size, maxHead))
	if err != nil {
		return nil, err
	}
	l, err := parseLayout(head, size)
	if err != nil {
		return nil, err
	}
	table, err := exactly(ctx, get, l.table, l.size)
	if err != nil {
		return nil, err
	}
	s, err := parseTable(table)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNotIntel, err)
	}
	// Copied, because what get gives may change later under it.
	s.layout, s.table = l, bytes.Clone(table)
	return s, nil
}

// Check tells whether a whole file is the one that was signed: its digest is the signed
// one, there is nothing after the signature, and the signature in it is the one that was
// verified.
func (s *Signature) Check(f io.ReaderAt, size int64) error {
	l, err := readLayout(f, size)
	if errors.Is(err, errPE) || err == nil && l != s.layout {
		return fmt.Errorf("%w: it does not end where the signature does", errOther)
	}
	if err != nil {
		return err
	}
	table, err := section(f, l.table, l.size)
	if err != nil {
		return err
	}
	if !bytes.Equal(table, s.table) {
		return fmt.Errorf("%w: it has another signature", errOther)
	}
	sum, err := l.digest(f)
	if err == nil && sum != s.Digest {
		err = fmt.Errorf("%w: it has another digest", errOther)
	}
	return err
}

// Digest is the Authenticode digest of a signed Windows program: the SHA-256 of all of it
// except for the signature and what changes when it is added. It says nothing of who
// signed. There cannot be anything after the signature, which would not be in the digest.
func Digest(f io.ReaderAt, size int64) ([32]byte, error) {
	l, err := readLayout(f, size)
	if err != nil {
		return [32]byte{}, err
	}
	return l.digest(f)
}

// layout is where a program has what its digest leaves out.
type layout struct {
	checksum, entry int64 // in the headers: four bytes, and the eight that point to the table
	table, size     int64 // the signature, always the last thing in the file
}

func readLayout(f io.ReaderAt, size int64) (layout, error) {
	if size <= 0 {
		return layout{}, errPE
	}
	head, err := section(f, 0, min(size, maxHead))
	if err != nil {
		return layout{}, err
	}
	return parseLayout(head, size)
}

func parseLayout(head []byte, size int64) (l layout, err error) {
	le := binary.LittleEndian
	if len(head) < 0x40 || string(head[:2]) != "MZ" {
		return l, errPE
	}
	const fixed = 24 // the mark and the header before the optional one
	pe := int64(le.Uint32(head[0x3c:]))
	if pe < 0x40 || pe+fixed+2 > int64(len(head)) || string(head[pe:pe+4]) != "PE\x00\x00" {
		return l, errPE
	}
	opt, length, dirs := pe+fixed, int64(le.Uint16(head[pe+20:])), int64(0)
	switch le.Uint16(head[opt:]) {
	case 0x10b:
		dirs = 96
	case 0x20b:
		dirs = 112
	default:
		return l, errPE
	}
	// The table is the fifth of the directories, whose number goes before them.
	if length < dirs+5*8 || opt+length > int64(len(head)) || le.Uint32(head[opt+dirs-4:]) < 5 {
		return l, errPE
	}
	l.checksum, l.entry = opt+64, opt+dirs+4*8
	l.table, l.size = int64(le.Uint32(head[l.entry:])), int64(le.Uint32(head[l.entry+4:]))
	if l.table < opt+length || l.size <= 8 || l.size > maxTable || l.table+l.size != size {
		return layout{}, errPE
	}
	return l, nil
}

func (l layout) digest(f io.ReaderAt) (sum [32]byte, err error) {
	h := sha256.New()
	for _, p := range [][2]int64{{0, l.checksum}, {l.checksum + 4, l.entry}, {l.entry + 8, l.table}} {
		n := p[1] - p[0]
		if _, err := io.CopyN(h, io.NewSectionReader(f, p[0], n), n); err != nil {
			return sum, err
		}
	}
	return [32]byte(h.Sum(nil)), nil
}

func section(f io.ReaderAt, off, n int64) ([]byte, error) {
	b := make([]byte, n)
	_, err := io.ReadFull(io.NewSectionReader(f, off, n), b)
	return b, err
}

// parseTable verifies the signature of a program: a header of eight bytes with its
// length, revision 2.0 and the type of PKCS#7, and then the PKCS#7.
func parseTable(t []byte) (*Signature, error) {
	le := binary.LittleEndian
	n := int64(le.Uint32(t))
	// It may be padded to eight bytes. A second signature would not be looked at.
	if n <= 8 || n > int64(len(t)) || int64(len(t))-n > 7 || len(bytes.Trim(t[n:], "\x00")) > 0 ||
		le.Uint16(t[4:]) != 0x200 || le.Uint16(t[6:]) != 2 {
		return nil, errPE
	}
	m, err := parse(t[8:n])
	if err != nil {
		return nil, err
	}
	token, err := m.attr(oidStamp)
	if err != nil {
		return nil, err
	}
	if token == nil {
		return nil, errors.New("the signature has no time stamp")
	}
	at, err := stampTime(token, m.value)
	if err != nil {
		return nil, fmt.Errorf("time stamp: %w", err)
	}
	sg, err := m.verify(nil, x509.VerifyOptions{
		Roots: codeRoots, CurrentTime: at, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
	})
	if err != nil {
		return nil, err
	}
	// Intel changes its certificate every year, so what counts is who it was given to.
	who := sg.leaf.Subject
	if !slices.Equal(who.Organization, []string{"Intel Corporation"}) || !slices.Equal(who.Country, []string{"US"}) {
		return nil, fmt.Errorf("it is signed by %s", who)
	}
	s := &Signature{At: at, Signer: who.String()}
	s.Digest, err = signedDigest(sg)
	return s, err
}

// signedDigest is the digest that a signature vouches for.
func signedDigest(s *signed) (sum [32]byte, err error) {
	var what struct {
		Type  asn1.ObjectIdentifier
		Value asn1.RawValue `asn1:"optional"`
	}
	var of struct {
		Hash  algorithm
		Value []byte
	}
	if !s.contentType.Equal(oidIndirectData) {
		return sum, errPE
	}
	rest, err := asn1.Unmarshal(s.content, &what)
	if err == nil {
		err = whole(rest, &of)
	}
	if err != nil {
		return sum, fmt.Errorf("%w: %v", errPE, err)
	}
	h, _, err := hashOf(of.Hash.OID)
	if err != nil || h != crypto.SHA256 || len(of.Value) != len(sum) || !what.Type.Equal(oidPEImage) {
		return sum, errPE
	}
	return [32]byte(of.Value), nil
}

// stampTime verifies an RFC 3161 time stamp of a signature, and gives its time.
func stampTime(token, signature []byte) (time.Time, error) {
	m, err := parse(token)
	if err != nil {
		return time.Time{}, err
	}
	var info struct {
		Version int
		Policy  asn1.ObjectIdentifier
		Of      struct {
			Hash  algorithm
			Value []byte
		}
		Serial *big.Int
		Time   time.Time `asn1:"generalized"`
	}
	if !m.contentType.Equal(oidStampInfo) {
		return time.Time{}, errPKCS7
	}
	if err := whole(m.content, &info); err != nil {
		return time.Time{}, err
	}
	h, _, err := hashOf(info.Of.Hash.OID)
	if err != nil {
		return time.Time{}, err
	}
	x := h.New()
	x.Write(signature)
	if !bytes.Equal(x.Sum(nil), info.Of.Value) {
		return time.Time{}, errors.New("it is for another signature")
	}
	_, err = m.verify(nil, x509.VerifyOptions{
		Roots: stampRoots, CurrentTime: info.Time, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageTimeStamping},
	})
	return info.Time, err
}
