package origin

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	_ "crypto/sha256" // the hashes a signature may use
	_ "crypto/sha512"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"time"
)

// What the rest of the package uses:
//
//	verify(der, detached, o) (*signed, error)            parse and verify at once
//	parse(der) (*message, error)                         only read: nothing is proved yet
//	(*message).verify(detached, o) (*signed, error)      prove it
//	(*message).attr(oid) ([]byte, error)                 an unauthenticated attribute
//	(*signed).attr(oid) ([]byte, error)                  the same
//
// attr gives the only value of the attribute, in DER with its tag and length, and nil
// without an error when it is absent.

const (
	maxMessage = 1 << 20 // Intel's are 10 KB
	maxCerts   = 32
	maxAttrs   = 64
	maxKeyBits = 8192 // checking with a huge key takes very long
)

var (
	oidSignedData  = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}
	oidContentType = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 3}
	oidDigest      = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 4}
	oidSigningTime = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 5}
	oidRSA         = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 1}
)

var errPKCS7 = errors.New("the signature is not well formed")

// signed is one signer of a PKCS#7 SignedData whose signature and chain have been
// verified.
type signed struct {
	leaf        *x509.Certificate
	content     []byte // the encapsulated content without its outer tag and length, nil when detached
	contentType asn1.ObjectIdentifier
	digest      []byte      // the messageDigest attribute, never empty
	hash        crypto.Hash // of messageDigest
	at          time.Time   // the signingTime attribute, zero if absent
	value       []byte      // the signature itself
	unsigned    []attribute // nobody vouches for these
}

// message is a SignedData as it was read. Nothing in it is proved.
type message struct {
	signed
	others []*x509.Certificate
	attrs  []byte // the authenticated attributes, as they were signed
}

type algorithm struct {
	OID    asn1.ObjectIdentifier
	Params asn1.RawValue `asn1:"optional"`
}

type attribute struct {
	Type   asn1.ObjectIdentifier
	Values asn1.RawValue // a SET
}

type contentInfo struct {
	Type    asn1.ObjectIdentifier
	Content asn1.RawValue `asn1:"optional,explicit,tag:0"`
}

type signedData struct {
	Version int
	Digests asn1.RawValue
	Content contentInfo
	Certs   asn1.RawValue `asn1:"optional,tag:0"`
	CRLs    asn1.RawValue `asn1:"optional,tag:1"`
	Signers asn1.RawValue
}

type signerInfo struct {
	Version int
	Cert    struct {
		Issuer asn1.RawValue
		Serial *big.Int
	}
	Digest    algorithm
	Signed    asn1.RawValue `asn1:"optional,tag:0"`
	Signature algorithm
	Value     []byte
	Unsigned  asn1.RawValue `asn1:"optional,tag:1"`
}

// hashOf names a hash, and the RSA signature that goes with it.
func hashOf(o asn1.ObjectIdentifier) (h crypto.Hash, withRSA asn1.ObjectIdentifier, err error) {
	switch o.String() {
	case "2.16.840.1.101.3.4.2.1":
		return crypto.SHA256, asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 11}, nil
	case "2.16.840.1.101.3.4.2.2":
		return crypto.SHA384, asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 12}, nil
	case "2.16.840.1.101.3.4.2.3":
		return crypto.SHA512, asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 13}, nil
	}
	return 0, nil, fmt.Errorf("the hash %v is not accepted", o)
}

// whole decodes a value that must take up all of b.
func whole(b []byte, v any) error {
	rest, err := asn1.Unmarshal(b, v)
	if err == nil && len(rest) > 0 {
		err = errPKCS7
	}
	return err
}

// set tells whether v is a SET and not something else in its place.
func set(v asn1.RawValue) bool {
	return v.Class == asn1.ClassUniversal && v.Tag == asn1.TagSet && v.IsCompound
}

// attributes reads a list of them. A repeated one is refused: which of the two counts
// would be up to the reader.
func attributes(b []byte) (list []attribute, err error) {
	for len(b) > 0 {
		var a attribute
		if b, err = asn1.Unmarshal(b, &a); err != nil {
			return nil, err
		}
		if !set(a.Values) || len(list) == maxAttrs || slices.ContainsFunc(list, func(o attribute) bool { return o.Type.Equal(a.Type) }) {
			return nil, errPKCS7
		}
		list = append(list, a)
	}
	return list, nil
}

// find gives the only value of an attribute, nil if it is absent.
func find(list []attribute, o asn1.ObjectIdentifier) ([]byte, error) {
	for _, a := range list {
		if a.Type.Equal(o) {
			var v asn1.RawValue
			return a.Values.Bytes, whole(a.Values.Bytes, &v)
		}
	}
	return nil, nil
}

func (s *signed) attr(o asn1.ObjectIdentifier) ([]byte, error) { return find(s.unsigned, o) }

// verify checks a PKCS#7 signature: that it is over these data, detached if they are
// not nil and otherwise the ones it carries, and that the signer descends from o.Roots,
// which must be given. o means what it means in x509: with no time it is now, and with no
// key usages, those of a web server.
func verify(der []byte, detached []byte, o x509.VerifyOptions) (*signed, error) {
	m, err := parse(der)
	if err != nil {
		return nil, err
	}
	return m.verify(detached, o)
}

func parse(der []byte) (*message, error) {
	if len(der) > maxMessage {
		return nil, errPKCS7
	}
	var ci contentInfo
	rest, err := asn1.Unmarshal(der, &ci)
	if err != nil {
		return nil, fmt.Errorf("PKCS#7: %w", err)
	}
	// Windows pads it to eight bytes.
	if !ci.Type.Equal(oidSignedData) || len(rest) > 7 || len(bytes.Trim(rest, "\x00")) > 0 {
		return nil, errPKCS7
	}
	var sd signedData
	if err := whole(ci.Content.Bytes, &sd); err != nil {
		return nil, fmt.Errorf("SignedData: %w", err)
	}
	m := &message{}
	m.contentType = sd.Content.Type
	if c := sd.Content.Content; len(c.FullBytes) > 0 {
		var v asn1.RawValue
		if err := whole(c.Bytes, &v); err != nil {
			return nil, fmt.Errorf("content: %w", err)
		}
		m.content = append([]byte{}, v.Bytes...)
	}
	var si signerInfo
	if !set(sd.Signers) {
		return nil, errPKCS7
	}
	if err := whole(sd.Signers.Bytes, &si); err != nil {
		return nil, fmt.Errorf("it must have one signer: %w", err)
	}
	if err := m.signer(&si); err != nil {
		return nil, err
	}
	return m, m.certificates(sd.Certs.Bytes, &si)
}

// signer reads what the signer says.
func (m *message) signer(si *signerInfo) error {
	h, withRSA, err := hashOf(si.Digest.OID)
	if err != nil {
		return err
	}
	if o := si.Signature.OID; !o.Equal(oidRSA) && !o.Equal(withRSA) {
		return fmt.Errorf("the signature algorithm %v is not accepted", o)
	}
	list, err := attributes(si.Signed.Bytes)
	if err != nil {
		return fmt.Errorf("signed attributes: %w", err)
	}
	if m.unsigned, err = attributes(si.Unsigned.Bytes); err != nil {
		return fmt.Errorf("unsigned attributes: %w", err)
	}
	var of asn1.ObjectIdentifier
	if v, err := find(list, oidContentType); err != nil || whole(v, &of) != nil || !of.Equal(m.contentType) {
		return errors.New("the signature is for another type of content")
	}
	if v, err := find(list, oidDigest); err != nil || whole(v, &m.digest) != nil || len(m.digest) != h.Size() {
		return errors.New("the signature does not say what it signs")
	}
	v, err := find(list, oidSigningTime)
	if err == nil && v != nil {
		err = whole(v, &m.at)
	}
	if err != nil {
		return fmt.Errorf("signing time: %w", err)
	}
	m.hash, m.value = h, si.Value
	// They are stored under a tag of their own, but signed as the SET they are.
	m.attrs = bytes.Clone(si.Signed.FullBytes)
	m.attrs[0] = asn1.TagSet | 0x20
	return nil
}

// certificates finds the one of the signer among those that come along.
func (m *message) certificates(b []byte, si *signerInfo) error {
	certs, err := x509.ParseCertificates(b)
	if err != nil {
		return fmt.Errorf("certificates: %w", err)
	}
	if len(certs) > maxCerts {
		return errPKCS7
	}
	for _, c := range certs {
		if k, ok := c.PublicKey.(*rsa.PublicKey); ok && k.N.BitLen() > maxKeyBits {
			return errors.New("a certificate has too large a key")
		}
		if m.leaf == nil && c.SerialNumber.Cmp(si.Cert.Serial) == 0 && bytes.Equal(c.RawIssuer, si.Cert.Issuer.FullBytes) {
			m.leaf = c
		} else {
			m.others = append(m.others, c)
		}
	}
	if m.leaf == nil {
		return errors.New("the certificate of the signer is missing")
	}
	return nil
}

func (m *message) verify(detached []byte, o x509.VerifyOptions) (*signed, error) {
	data := m.content
	switch {
	case o.Roots == nil: // x509 would trust the roots of the system
		return nil, errors.New("there are no roots to trust")
	case detached == nil && data == nil:
		return nil, errors.New("the signature comes without its content")
	case detached != nil && data != nil:
		return nil, errors.New("the signature has a content of its own")
	case detached != nil:
		data = detached
	}
	x := m.hash.New()
	x.Write(data)
	if !bytes.Equal(x.Sum(nil), m.digest) {
		return nil, errors.New("the signature is for other data")
	}
	if o.Intermediates == nil {
		o.Intermediates = x509.NewCertPool()
	} else {
		o.Intermediates = o.Intermediates.Clone()
	}
	for _, c := range m.others {
		o.Intermediates.AddCert(c)
	}
	if _, err := m.leaf.Verify(o); err != nil {
		return nil, err
	}
	key, ok := m.leaf.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("the key of the signer is not RSA")
	}
	x = m.hash.New()
	x.Write(m.attrs)
	if err := rsa.VerifyPKCS1v15(key, m.hash, x.Sum(nil), m.value); err != nil {
		return nil, err
	}
	s := m.signed
	return &s, nil
}
