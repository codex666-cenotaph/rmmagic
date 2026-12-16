// Package authenticode inspects the Authenticode signature of a Windows PE
// file (e.g. the agent .exe) for display: who signed it, the certificate
// chain it carries, whether it is timestamped, and whether the file is
// unmodified since signing.
//
// It checks integrity (the file's Authenticode digest matches the signed
// digest, and the signature over the signed attributes verifies with the
// signer's key) but deliberately does NOT decide trust: code-signing roots
// are not in the TLS root store, and Windows makes that call itself. Only
// the standard library is used.
package authenticode

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
	"unicode/utf16"

	_ "crypto/sha256" // register SHA-256 for crypto.Hash
	_ "crypto/sha512" // register SHA-384/512
)

// Info describes a PE file's Authenticode signature.
type Info struct {
	Signed          bool       `json:"signed"`
	DigestAlgorithm string     `json:"digest_algorithm,omitempty"`
	ProgramName     string     `json:"program_name,omitempty"`
	IntegrityOK     bool       `json:"integrity_ok"`
	IntegrityError  string     `json:"integrity_error,omitempty"`
	Signer          *Cert      `json:"signer,omitempty"`
	Chain           []Cert     `json:"chain,omitempty"` // signer first, then issuers found in the signature
	Timestamp       *Timestamp `json:"timestamp,omitempty"`
}

// Cert is a display summary of an X.509 certificate.
type Cert struct {
	Subject      string    `json:"subject"`
	Issuer       string    `json:"issuer"`
	CommonName   string    `json:"common_name"`
	Organization string    `json:"organization,omitempty"`
	Thumbprint   string    `json:"thumbprint"` // SHA-1, uppercase hex (as Windows shows it)
	SerialNumber string    `json:"serial_number"`
	NotBefore    time.Time `json:"not_before"`
	NotAfter     time.Time `json:"not_after"`
	CodeSigning  bool      `json:"code_signing"`
	// KeyAlgorithm is the certificate's public key ("RSA 3072", "ECDSA
	// P-256"); SignatureAlgorithm how its issuer signed it.
	KeyAlgorithm       string `json:"key_algorithm,omitempty"`
	SignatureAlgorithm string `json:"signature_algorithm,omitempty"`
}

// Timestamp is the countersignature proving when the file was signed.
type Timestamp struct {
	Time      time.Time `json:"time"`
	Kind      string    `json:"kind"` // "rfc3161" or "authenticode"
	Authority string    `json:"authority,omitempty"`
	// Matches is true when the timestamp covers this signature (its message
	// imprint equals the hash of the signer's signature value).
	Matches bool `json:"matches"`
}

var (
	oidSignedData        = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}
	oidSpcIndirectData   = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 311, 2, 1, 4}
	oidSpcSpOpusInfo     = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 311, 2, 1, 12}
	oidMessageDigest     = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 4}
	oidSigningTime       = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 5}
	oidCounterSignature  = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 6}
	oidRFC3161CounterSig = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 311, 3, 3, 1}
	oidTSTInfo           = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 16, 1, 4}
	oidEKUCodeSigning    = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 3}
)

var hashByOID = map[string]crypto.Hash{
	"1.3.14.3.2.26":          crypto.SHA1,
	"2.16.840.1.101.3.4.2.1": crypto.SHA256,
	"2.16.840.1.101.3.4.2.2": crypto.SHA384,
	"2.16.840.1.101.3.4.2.3": crypto.SHA512,
}

var hashName = map[crypto.Hash]string{
	crypto.SHA1: "SHA-1", crypto.SHA256: "SHA-256", crypto.SHA384: "SHA-384", crypto.SHA512: "SHA-512",
}

// ErrNotPE is returned for input that is not a PE file.
var ErrNotPE = errors.New("not a PE (Windows executable) file")

// ---- ASN.1 structures (PKCS#7 / CMS SignedData, Authenticode) ----

type contentInfo struct {
	ContentType asn1.ObjectIdentifier
	Content     asn1.RawValue `asn1:"explicit,optional,tag:0"`
}

type rawCertificates struct {
	Raw asn1.RawContent
}

type signedData struct {
	Version          int
	DigestAlgorithms []pkix.AlgorithmIdentifier `asn1:"set"`
	ContentInfo      contentInfo
	Certificates     rawCertificates `asn1:"optional,tag:0"`
	CRLs             asn1.RawValue   `asn1:"optional,tag:1"`
	SignerInfos      []signerInfo    `asn1:"set"`
}

type issuerAndSerial struct {
	Issuer asn1.RawValue
	Serial *big.Int
}

type signerInfo struct {
	Version            int
	IssuerAndSerial    issuerAndSerial
	DigestAlgorithm    pkix.AlgorithmIdentifier
	AuthAttributes     asn1.RawValue `asn1:"optional,tag:0"`
	SignatureAlgorithm pkix.AlgorithmIdentifier
	Signature          []byte
	UnauthAttributes   asn1.RawValue `asn1:"optional,tag:1"`
}

type attribute struct {
	Type   asn1.ObjectIdentifier
	Values asn1.RawValue `asn1:"set"`
}

type digestInfo struct {
	Algorithm pkix.AlgorithmIdentifier
	Digest    []byte
}

type spcIndirectData struct {
	Data          asn1.RawValue
	MessageDigest digestInfo
}

type messageImprint struct {
	Algorithm pkix.AlgorithmIdentifier
	Hashed    []byte
}

type tstInfo struct {
	Version        int
	Policy         asn1.ObjectIdentifier
	MessageImprint messageImprint
	Serial         *big.Int
	GenTime        time.Time `asn1:"generalized"`
}

// ---- PE layout ----

type peLayout struct {
	checksumOff int // offset of OptionalHeader.CheckSum
	secDirOff   int // offset of the Certificate Table data-directory entry
	certOff     int // file offset of the attribute certificate table (0 if none)
	certSize    int
}

func parsePE(b []byte) (peLayout, error) {
	var l peLayout
	if len(b) < 0x40 || b[0] != 'M' || b[1] != 'Z' {
		return l, ErrNotPE
	}
	pe := int(binary.LittleEndian.Uint32(b[0x3c:]))
	if pe < 0 || pe+24 > len(b) || !bytes.Equal(b[pe:pe+4], []byte("PE\x00\x00")) {
		return l, ErrNotPE
	}
	opt := pe + 24
	if opt+2 > len(b) {
		return l, ErrNotPE
	}
	var dirBase, numDirsOff int
	switch binary.LittleEndian.Uint16(b[opt:]) {
	case 0x10b: // PE32
		dirBase, numDirsOff = opt+96, opt+92
	case 0x20b: // PE32+
		dirBase, numDirsOff = opt+112, opt+108
	default:
		return l, fmt.Errorf("%w: unknown optional header magic", ErrNotPE)
	}
	if dirBase+5*8 > len(b) || numDirsOff+4 > len(b) {
		return l, fmt.Errorf("%w: truncated headers", ErrNotPE)
	}
	if binary.LittleEndian.Uint32(b[numDirsOff:]) < 5 {
		return l, fmt.Errorf("%w: no certificate table directory", ErrNotPE)
	}
	l.checksumOff = opt + 64
	l.secDirOff = dirBase + 4*8
	off := binary.LittleEndian.Uint32(b[l.secDirOff:])
	size := binary.LittleEndian.Uint32(b[l.secDirOff+4:])
	if size != 0 {
		if uint64(off)+uint64(size) > uint64(len(b)) || int(off) < l.secDirOff+8 {
			return l, errors.New("certificate table points outside the file")
		}
		l.certOff, l.certSize = int(off), int(size)
	}
	return l, nil
}

// peDigest computes the Authenticode hash: the whole file except the
// CheckSum field, the Certificate Table directory entry and the table itself.
func peDigest(b []byte, l peLayout, h crypto.Hash) []byte {
	w := h.New()
	end := len(b)
	if l.certSize > 0 {
		end = l.certOff
	}
	w.Write(b[:l.checksumOff])
	w.Write(b[l.checksumOff+4 : l.secDirOff])
	w.Write(b[l.secDirOff+8 : end])
	if l.certSize > 0 && l.certOff+l.certSize < len(b) {
		w.Write(b[l.certOff+l.certSize:])
	}
	return w.Sum(nil)
}

// ---- Inspect ----

// Inspect parses the PE file and its Authenticode signature. It returns an
// error only when the input is not a PE file or the signature structure
// cannot be parsed at all; verification failures are reported in Info.
func Inspect(b []byte) (Info, error) {
	var info Info
	l, err := parsePE(b)
	if err != nil {
		return info, err
	}
	if l.certSize == 0 {
		return info, nil // unsigned
	}
	// WIN_CERTIFICATE: dwLength, wRevision, wCertificateType, bCertificate.
	if l.certSize < 8 {
		return info, errors.New("certificate table too small")
	}
	tbl := b[l.certOff : l.certOff+l.certSize]
	n := int(binary.LittleEndian.Uint32(tbl))
	if n < 8 || n > len(tbl) {
		return info, errors.New("invalid WIN_CERTIFICATE length")
	}
	if typ := binary.LittleEndian.Uint16(tbl[6:]); typ != 2 {
		return info, fmt.Errorf("unsupported certificate type %d", typ)
	}
	info.Signed = true

	sd, certs, err := parseSignedData(tbl[8:n])
	if err != nil {
		return info, fmt.Errorf("parse signature: %w", err)
	}
	if len(sd.SignerInfos) != 1 {
		return info, fmt.Errorf("expected 1 signer, found %d", len(sd.SignerInfos))
	}
	si := sd.SignerInfos[0]
	signer := findCert(certs, si.IssuerAndSerial)
	if signer != nil {
		c := summarize(signer)
		info.Signer = &c
		info.Chain = buildChain(signer, certs)
	}

	h, ok := hashByOID[si.DigestAlgorithm.Algorithm.String()]
	if !ok || !h.Available() {
		info.IntegrityError = "unsupported digest algorithm " + si.DigestAlgorithm.Algorithm.String()
		return info, nil
	}
	info.DigestAlgorithm = hashName[h]

	authAttrs := parseAttributes(si.AuthAttributes.Bytes)
	if v, ok := authAttrs[oidSpcSpOpusInfo.String()]; ok {
		info.ProgramName = opusProgramName(v)
	}
	info.Timestamp = parseTimestamp(parseAttributes(si.UnauthAttributes.Bytes), si.Signature)

	info.IntegrityOK, info.IntegrityError = verify(b, l, sd, si, signer, authAttrs, h)
	return info, nil
}

func verify(b []byte, l peLayout, sd signedData, si signerInfo, signer *x509.Certificate,
	authAttrs map[string][]byte, h crypto.Hash) (bool, string) {
	if !sd.ContentInfo.ContentType.Equal(oidSpcIndirectData) {
		return false, "signature does not contain Authenticode content"
	}
	// The signed content (SpcIndirectDataContent) carries the file digest.
	var ind spcIndirectData
	if _, err := asn1.Unmarshal(sd.ContentInfo.Content.Bytes, &ind); err != nil {
		return false, "malformed Authenticode content"
	}
	fh, ok := hashByOID[ind.MessageDigest.Algorithm.Algorithm.String()]
	if !ok || !fh.Available() {
		return false, "unsupported file digest algorithm"
	}
	if !bytes.Equal(peDigest(b, l, fh), ind.MessageDigest.Digest) {
		return false, "file was modified after it was signed"
	}
	// messageDigest attribute = hash of the content's value (without its
	// outer tag/length — an Authenticode quirk).
	var content asn1.RawValue
	if _, err := asn1.Unmarshal(sd.ContentInfo.Content.Bytes, &content); err != nil {
		return false, "malformed Authenticode content"
	}
	md, ok := authAttrs[oidMessageDigest.String()]
	var mdVal []byte
	if ok {
		_, _ = asn1.Unmarshal(md, &mdVal)
	}
	cw := h.New()
	cw.Write(content.Bytes)
	if mdVal == nil || !bytes.Equal(cw.Sum(nil), mdVal) {
		return false, "signed attributes do not match the signed content"
	}
	if signer == nil {
		return false, "signer certificate not included in the signature"
	}
	if len(si.AuthAttributes.FullBytes) == 0 {
		return false, "signature has no signed attributes"
	}
	// The signature covers the DER of the attributes as a SET (tag 0x31).
	signed := append([]byte{0x31}, si.AuthAttributes.FullBytes[1:]...)
	aw := h.New()
	aw.Write(signed)
	digest := aw.Sum(nil)
	switch pub := signer.PublicKey.(type) {
	case *rsa.PublicKey:
		if err := rsa.VerifyPKCS1v15(pub, h, digest, si.Signature); err != nil {
			return false, "signature does not verify with the signer certificate"
		}
	case *ecdsa.PublicKey:
		if !ecdsa.VerifyASN1(pub, digest, si.Signature) {
			return false, "signature does not verify with the signer certificate"
		}
	default:
		return false, "unsupported signer key type"
	}
	return true, ""
}

func parseSignedData(der []byte) (signedData, []*x509.Certificate, error) {
	var sd signedData
	var ci contentInfo
	if _, err := asn1.Unmarshal(der, &ci); err != nil {
		return sd, nil, err
	}
	if !ci.ContentType.Equal(oidSignedData) {
		return sd, nil, errors.New("not PKCS#7 SignedData")
	}
	if _, err := asn1.Unmarshal(ci.Content.Bytes, &sd); err != nil {
		return sd, nil, err
	}
	var certs []*x509.Certificate
	if len(sd.Certificates.Raw) > 0 {
		var raw asn1.RawValue
		if _, err := asn1.Unmarshal(sd.Certificates.Raw, &raw); err == nil {
			certs, _ = x509.ParseCertificates(raw.Bytes)
		}
	}
	return sd, certs, nil
}

// parseAttributes maps attribute OID -> first value's full DER.
func parseAttributes(b []byte) map[string][]byte {
	out := map[string][]byte{}
	for len(b) > 0 {
		var a attribute
		rest, err := asn1.Unmarshal(b, &a)
		if err != nil {
			break
		}
		b = rest
		var v asn1.RawValue
		if _, err := asn1.Unmarshal(a.Values.Bytes, &v); err == nil {
			if _, dup := out[a.Type.String()]; !dup {
				out[a.Type.String()] = v.FullBytes
			}
		}
	}
	return out
}

func findCert(certs []*x509.Certificate, ias issuerAndSerial) *x509.Certificate {
	for _, c := range certs {
		if ias.Serial != nil && c.SerialNumber.Cmp(ias.Serial) == 0 && bytes.Equal(c.RawIssuer, ias.Issuer.FullBytes) {
			return c
		}
	}
	return nil
}

func buildChain(leaf *x509.Certificate, certs []*x509.Certificate) []Cert {
	chain := []Cert{summarize(leaf)}
	cur := leaf
	used := map[*x509.Certificate]bool{leaf: true}
	for len(chain) < len(certs)+1 {
		if bytes.Equal(cur.RawIssuer, cur.RawSubject) {
			break // self-signed root
		}
		var next *x509.Certificate
		for _, c := range certs {
			if !used[c] && bytes.Equal(c.RawSubject, cur.RawIssuer) {
				next = c
				break
			}
		}
		if next == nil {
			break
		}
		used[next] = true
		chain = append(chain, summarize(next))
		cur = next
	}
	return chain
}

// rdnShort names the attribute types seen in code-signing certificates;
// pkix.Name.String() has no short name for e.g. emailAddress and would
// print "1.2.840.113549.1.9.1=#16…".
var rdnShort = map[string]string{
	"2.5.4.3": "CN", "2.5.4.5": "SERIALNUMBER", "2.5.4.6": "C", "2.5.4.7": "L",
	"2.5.4.8": "S", "2.5.4.9": "STREET", "2.5.4.10": "O", "2.5.4.11": "OU",
	"2.5.4.15": "businessCategory", "2.5.4.17": "PostalCode",
	"1.2.840.113549.1.9.1":       "E",
	"1.3.6.1.4.1.311.60.2.1.1":   "JurisdictionL",
	"1.3.6.1.4.1.311.60.2.1.2":   "JurisdictionS",
	"1.3.6.1.4.1.311.60.2.1.3":   "JurisdictionC",
	"0.9.2342.19200300.100.1.25": "DC",
}

// formatDN renders a DN most-specific first ("E=…, CN=…, O=…, C=…"), the
// way Windows and ScreenConnect show certificate subjects.
func formatDN(raw []byte) string {
	var seq pkix.RDNSequence
	if _, err := asn1.Unmarshal(raw, &seq); err != nil {
		return ""
	}
	var parts []string
	for i := len(seq) - 1; i >= 0; i-- {
		for _, atv := range seq[i] {
			k := rdnShort[atv.Type.String()]
			if k == "" {
				k = atv.Type.String()
			}
			parts = append(parts, k+"="+fmt.Sprint(atv.Value))
		}
	}
	return strings.Join(parts, ", ")
}

func summarize(c *x509.Certificate) Cert {
	sum := sha1.Sum(c.Raw)
	out := Cert{
		Subject:      formatDN(c.RawSubject),
		Issuer:       formatDN(c.RawIssuer),
		CommonName:   c.Subject.CommonName,
		Thumbprint:   strings.ToUpper(hex.EncodeToString(sum[:])),
		SerialNumber: strings.ToUpper(c.SerialNumber.Text(16)),
		NotBefore:    c.NotBefore.UTC(),
		NotAfter:     c.NotAfter.UTC(),

		KeyAlgorithm:       KeyAlgorithm(c),
		SignatureAlgorithm: c.SignatureAlgorithm.String(),
	}
	if len(c.Subject.Organization) > 0 {
		out.Organization = c.Subject.Organization[0]
	}
	for _, u := range c.ExtKeyUsage {
		if u == x509.ExtKeyUsageCodeSigning {
			out.CodeSigning = true
		}
	}
	for _, u := range c.UnknownExtKeyUsage {
		if u.Equal(oidEKUCodeSigning) {
			out.CodeSigning = true
		}
	}
	return out
}

// opusProgramName extracts SpcSpOpusInfo.programName (BMPString or IA5).
func opusProgramName(der []byte) string {
	var seq asn1.RawValue
	if _, err := asn1.Unmarshal(der, &seq); err != nil {
		return ""
	}
	rest := seq.Bytes
	for len(rest) > 0 {
		var el asn1.RawValue
		var err error
		if rest, err = asn1.Unmarshal(rest, &el); err != nil {
			return ""
		}
		if el.Class != asn1.ClassContextSpecific || el.Tag != 0 {
			continue
		}
		var s asn1.RawValue
		if _, err := asn1.Unmarshal(el.Bytes, &s); err != nil {
			return ""
		}
		switch s.Tag {
		case 0: // BMPString (UTF-16BE)
			if len(s.Bytes)%2 != 0 {
				return ""
			}
			u := make([]uint16, len(s.Bytes)/2)
			for i := range u {
				u[i] = binary.BigEndian.Uint16(s.Bytes[2*i:])
			}
			return string(utf16.Decode(u))
		case 1: // IA5String
			return string(s.Bytes)
		}
	}
	return ""
}

func parseTimestamp(unauth map[string][]byte, signature []byte) *Timestamp {
	if der, ok := unauth[oidRFC3161CounterSig.String()]; ok {
		sd, certs, err := parseSignedData(der)
		if err != nil || !sd.ContentInfo.ContentType.Equal(oidTSTInfo) {
			return nil
		}
		var octets []byte
		if _, err := asn1.Unmarshal(sd.ContentInfo.Content.Bytes, &octets); err != nil {
			return nil
		}
		var tst tstInfo
		if _, err := asn1.Unmarshal(octets, &tst); err != nil {
			return nil
		}
		ts := &Timestamp{Time: tst.GenTime.UTC(), Kind: "rfc3161"}
		if h, ok := hashByOID[tst.MessageImprint.Algorithm.Algorithm.String()]; ok && h.Available() {
			w := h.New()
			w.Write(signature)
			ts.Matches = bytes.Equal(w.Sum(nil), tst.MessageImprint.Hashed)
		}
		if len(sd.SignerInfos) > 0 {
			if c := findCert(certs, sd.SignerInfos[0].IssuerAndSerial); c != nil {
				ts.Authority = displayName(c)
			}
		}
		return ts
	}
	if der, ok := unauth[oidCounterSignature.String()]; ok {
		var csi signerInfo
		if _, err := asn1.Unmarshal(der, &csi); err != nil {
			return nil
		}
		attrs := parseAttributes(csi.AuthAttributes.Bytes)
		st, ok := attrs[oidSigningTime.String()]
		if !ok {
			return nil
		}
		var t time.Time
		if _, err := asn1.Unmarshal(st, &t); err != nil {
			return nil
		}
		ts := &Timestamp{Time: t.UTC(), Kind: "authenticode"}
		if md, ok := attrs[oidMessageDigest.String()]; ok {
			var v []byte
			if _, err := asn1.Unmarshal(md, &v); err == nil {
				if h, ok := hashByOID[csi.DigestAlgorithm.Algorithm.String()]; ok && h.Available() {
					w := h.New()
					w.Write(signature)
					ts.Matches = bytes.Equal(w.Sum(nil), v)
				}
			}
		}
		return ts
	}
	return nil
}

func displayName(c *x509.Certificate) string {
	if c.Subject.CommonName != "" {
		return c.Subject.CommonName
	}
	return c.Subject.String()
}

// KeyAlgorithm names a certificate's public key with its size.
func KeyAlgorithm(c *x509.Certificate) string {
	switch k := c.PublicKey.(type) {
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", k.N.BitLen())
	case *ecdsa.PublicKey:
		return "ECDSA " + k.Curve.Params().Name
	}
	return c.PublicKeyAlgorithm.String()
}
