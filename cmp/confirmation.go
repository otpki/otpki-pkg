package cmp

import (
	"crypto/sha1" //nolint:gosec // Confirmation must support the server's legacy SHA-1 certificates.
	"crypto/sha256"
	"crypto/sha3"
	"crypto/sha512"
	"encoding/asn1"
	"fmt"
	"time"

	iogocrypto "github.com/otpki/iogo/crypto"
	"github.com/otpki/iogo/crypto/x509"
	"github.com/otpki/otpki-pkg/oids"
	"github.com/otpki/otpki-pkg/pkiutil"
)

const (
	VersionCMP2000 = 2
	VersionCMP2021 = 3
	// PKCS10CertReqID identifies the single request in a p10cr exchange.
	PKCS10CertReqID = -1
)

// StatusInfo parses the optional status; omission means acceptance. Keep the
// public raw field compatible with callers that inspect the original encoding.
func (s CertStatus) StatusInfo() (PKIStatusInfo, error) {
	if len(s.Status.FullBytes) == 0 && len(s.Status.Bytes) == 0 && s.Status.Tag == 0 {
		return PKIStatusInfo{}, nil
	}
	return decodePKIStatusInfo(s.Status)
}

func decodePKIStatusInfo(raw asn1.RawValue) (PKIStatusInfo, error) {
	var status PKIStatusInfo
	encoded, err := asn1.Marshal(raw)
	if err != nil {
		return status, err
	}
	var sequence asn1.RawValue
	rest, err := asn1.Unmarshal(encoded, &sequence)
	if err != nil || len(rest) != 0 || sequence.Class != asn1.ClassUniversal || sequence.Tag != asn1.TagSequence {
		return status, fmt.Errorf("invalid CMP status")
	}
	rest, err = asn1.Unmarshal(sequence.Bytes, &status.Status)
	if err != nil {
		return status, err
	}
	if len(rest) > 0 && rest[0] == pkiutil.DerSequence {
		rest, err = asn1.Unmarshal(rest, &status.StatusString)
		if err != nil {
			return status, err
		}
	}
	if len(rest) > 0 {
		rest, err = asn1.Unmarshal(rest, &status.FailInfo)
		if err != nil {
			return status, err
		}
	}
	if len(rest) != 0 {
		return status, fmt.Errorf("unexpected CMP status fields")
	}
	return status, nil
}

// A RawValue optional field otherwise consumes hashAlg when statusInfo is
// omitted. Decode the optional fields by their actual ASN.1 tags instead.
func decodeCertConfirmContent(der []byte) (CertConfirmContent, error) {
	var entries []asn1.RawValue
	rest, err := asn1.Unmarshal(der, &entries)
	if err != nil || len(rest) != 0 {
		return nil, fmt.Errorf("invalid certConf sequence")
	}
	content := make(CertConfirmContent, 0, len(entries))
	for _, entry := range entries {
		if entry.Class != asn1.ClassUniversal || entry.Tag != asn1.TagSequence || !entry.IsCompound {
			return nil, fmt.Errorf("invalid CertStatus sequence")
		}
		var status CertStatus
		remaining, err := asn1.Unmarshal(entry.Bytes, &status.CertHash)
		if err != nil {
			return nil, err
		}
		remaining, err = asn1.Unmarshal(remaining, &status.CertReqID)
		if err != nil {
			return nil, err
		}
		if len(remaining) > 0 && remaining[0] == pkiutil.DerSequence {
			remaining, err = asn1.Unmarshal(remaining, &status.Status)
			if err != nil {
				return nil, err
			}
			if _, err := status.StatusInfo(); err != nil {
				return nil, err
			}
		}
		if len(remaining) > 0 {
			var wrapper asn1.RawValue
			remaining, err = asn1.Unmarshal(remaining, &wrapper)
			if err != nil || wrapper.Class != asn1.ClassContextSpecific || wrapper.Tag != 0 || !wrapper.IsCompound {
				return nil, fmt.Errorf("invalid certConf hashAlg")
			}
			trailing, err := asn1.Unmarshal(wrapper.Bytes, &status.HashAlg)
			if err != nil || len(trailing) != 0 {
				return nil, fmt.Errorf("invalid certConf hashAlg")
			}
		}
		if len(remaining) != 0 {
			return nil, fmt.Errorf("unexpected certConf fields")
		}
		content = append(content, status)
	}
	return content, nil
}

// ImplicitConfirmation validates the NULL-valued negotiation extension.
func ImplicitConfirmation(header PKIHeader) (bool, error) {
	found := false
	for _, info := range header.GeneralInfo {
		if !info.InfoType.Equal(oids.OidCMPImplicitConfirm) {
			continue
		}
		if found || string(info.InfoValue.FullBytes) != string(asn1.NullBytes) {
			return false, fmt.Errorf("invalid or duplicate implicitConfirm")
		}
		found = true
	}
	return found, nil
}

// ConfirmationDeadline returns the absolute deadline advertised by the server.
func ConfirmationDeadline(header PKIHeader) (time.Time, error) {
	var deadline time.Time
	for _, info := range header.GeneralInfo {
		if !info.InfoType.Equal(oids.OidCMPConfirmWaitTime) {
			continue
		}
		if !deadline.IsZero() {
			return time.Time{}, fmt.Errorf("duplicate confirmWaitTime")
		}
		rest, err := asn1.UnmarshalWithParams(info.InfoValue.FullBytes, &deadline, "generalized")
		if err != nil || len(rest) != 0 || deadline.IsZero() {
			return time.Time{}, fmt.Errorf("invalid confirmWaitTime")
		}
	}
	return deadline, nil
}

// CertificateHashAlgorithm selects the certConf digest from the certificate's
// signature algorithm (RFC 9810 5.3.18 and RFC 9481 3.3). The bool indicates
// that hashAlg must be sent explicitly, requiring CMP version 3.
func CertificateHashAlgorithm(cert *x509.Certificate) (pkiutil.AlgorithmIdentifier, bool, error) {
	if cert == nil || len(cert.Raw) == 0 {
		return pkiutil.AlgorithmIdentifier{}, false, fmt.Errorf("missing certificate")
	}
	var oid asn1.ObjectIdentifier
	explicit := false
	switch cert.SignatureAlgorithm {
	case x509.UnknownSignatureAlgorithm, x509.MD2WithRSA, x509.MD5WithRSA, x509.DSAWithSHA1:
		return pkiutil.AlgorithmIdentifier{}, false, fmt.Errorf("unsupported certificate signature digest")
	case x509.SHA1WithRSA, x509.ECDSAWithSHA1:
		oid = oids.OidASN1SHA1
	case x509.ECDSAWithSHA224:
		oid = oids.OidASN1SHA224
	case x509.SHA256WithRSA, x509.SHA256WithRSAPSS, x509.DSAWithSHA256, x509.ECDSAWithSHA256:
		oid = oids.OidASN1SHA256
	case x509.SHA384WithRSA, x509.SHA384WithRSAPSS, x509.ECDSAWithSHA384:
		oid = oids.OidASN1SHA384
	case x509.SHA512WithRSA, x509.SHA512WithRSAPSS, x509.ECDSAWithSHA512, x509.PureEd25519:
		oid = oids.OidASN1SHA512
	case x509.PureEd448:
		oid = oids.OidASN1SHAKE256
	case x509.ECDSAWithSHA3256, x509.SHA3256WithRSA:
		oid = oids.OidASN1SHA3_256
	case x509.ECDSAWithSHA3384, x509.SHA3384WithRSA:
		oid = oids.OidASN1SHA3_384
	case x509.ECDSAWithSHA3512, x509.SHA3512WithRSA:
		oid = oids.OidASN1SHA3_512
	case x509.ECDSAWithSHAKE128, x509.SHAKE128WithRSAPSS:
		oid = oids.OidASN1SHAKE128
	case x509.ECDSAWithSHAKE256, x509.SHAKE256WithRSAPSS:
		oid = oids.OidASN1SHAKE256
	case x509.MLDSA44, x509.MLDSA65, x509.MLDSA87,
		x509.PureEdDilithium2, x509.PureEdDilithium3,
		x509.PureDilithium2, x509.PureDilithium3, x509.PureDilithium5,
		x509.SLHDSAWithSHA128s, x509.SLHDSAWithSHA128f,
		x509.SLHDSAWithSHA192s, x509.SLHDSAWithSHA192f,
		x509.SLHDSAWithSHA256s, x509.SLHDSAWithSHA256f,
		x509.SLHDSAWithSHAKE128s, x509.SLHDSAWithSHAKE128f,
		x509.SLHDSAWithSHAKE192s, x509.SLHDSAWithSHAKE192f,
		x509.SLHDSAWithSHAKE256s, x509.SLHDSAWithSHAKE256f:
		oid, explicit = oids.OidASN1SHA256, true
	default:
		return pkiutil.AlgorithmIdentifier{}, false, fmt.Errorf("unsupported certificate signature digest")
	}
	return pkiutil.AlgorithmIdentifier{Algorithm: oid}, explicit, nil
}

// CertificateHash hashes the exact issued DER, never a re-encoded certificate.
// An empty algorithm selects the digest specified for the certificate signature.
func CertificateHash(cert *x509.Certificate, algorithm pkiutil.AlgorithmIdentifier) ([]byte, error) {
	selected, _, err := CertificateHashAlgorithm(cert)
	if err != nil {
		return nil, err
	}
	if len(algorithm.Algorithm) != 0 {
		// RFC 9481 3.3 mandates the certConf digest for EdDSA certificates.
		if (cert.SignatureAlgorithm == x509.PureEd25519 || cert.SignatureAlgorithm == x509.PureEd448) && !algorithm.Algorithm.Equal(selected.Algorithm) {
			return nil, fmt.Errorf("unsupported EdDSA certificate confirmation digest")
		}
		selected = algorithm
	}
	if len(selected.Parameters.FullBytes) != 0 && string(selected.Parameters.FullBytes) != string(asn1.NullBytes) {
		return nil, fmt.Errorf("unsupported certConf hash parameters")
	}
	switch {
	case selected.Algorithm.Equal(oids.OidASN1SHA1):
		// Match the digest of legacy certificates the server can issue.
		hash := sha1.Sum(cert.Raw) //nolint:gosec // Match the issued certificate's signature digest.
		return hash[:], nil
	case selected.Algorithm.Equal(oids.OidASN1SHA224):
		hash := sha256.Sum224(cert.Raw)
		return hash[:], nil
	case selected.Algorithm.Equal(oids.OidASN1SHA3_256):
		hash := sha3.Sum256(cert.Raw)
		return hash[:], nil
	case selected.Algorithm.Equal(oids.OidASN1SHA3_384):
		hash := sha3.Sum384(cert.Raw)
		return hash[:], nil
	case selected.Algorithm.Equal(oids.OidASN1SHA3_512):
		hash := sha3.Sum512(cert.Raw)
		return hash[:], nil
	case selected.Algorithm.Equal(oids.OidASN1SHA256):
		hash := sha256.Sum256(cert.Raw)
		return hash[:], nil
	case selected.Algorithm.Equal(oids.OidASN1SHA384):
		hash := sha512.Sum384(cert.Raw)
		return hash[:], nil
	case selected.Algorithm.Equal(oids.OidASN1SHA512):
		hash := sha512.Sum512(cert.Raw)
		return hash[:], nil
	case selected.Algorithm.Equal(oids.OidASN1SHAKE128):
		return sha3.SumSHAKE128(cert.Raw, iogocrypto.SHAKE128.Size()), nil
	case selected.Algorithm.Equal(oids.OidASN1SHAKE256):
		return sha3.SumSHAKE256(cert.Raw, iogocrypto.SHAKE256.Size()), nil
	default:
		return nil, fmt.Errorf("unsupported certConf digest %s", selected.Algorithm)
	}
}
