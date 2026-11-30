package cmp

import (
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha3"
	"crypto/sha512"
	"encoding/asn1"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	iogocrypto "github.com/otpki/iogo/crypto"
	"github.com/otpki/iogo/crypto/x509"
	"github.com/otpki/otpki-pkg/oids"
	"github.com/otpki/otpki-pkg/pkiutil"
	"github.com/stretchr/testify/require"
)

func TestCertConfOptionalFieldsDER(t *testing.T) {
	t.Parallel()
	// Independent DER encodings: OCTET STRING hash, INTEGER request ID, then
	// optional SEQUENCE statusInfo and explicit [0] AlgorithmIdentifier.
	base := "0420" + strings.Repeat("01", 32) + "020107"
	for _, tt := range []struct {
		name, der string
		status    int
		hashAlg   bool
	}{
		{name: "omitted status", der: "30273025" + base},
		{name: "explicit acceptance", der: "302c302a" + base + "3003020100"},
		{name: "explicit rejection", der: "302c302a" + base + "3003020102", status: PKIStatusRejection},
		{name: "rejection with only failInfo", der: "3030302e" + base + "300702010203020780", status: PKIStatusRejection},
		{name: "hash without status", der: "30363034" + base + "a00d300b0609608648016503040201", hashAlg: true},
		{name: "hash with rejection", der: "303b3039" + base + "3003020102a00d300b0609608648016503040201", status: PKIStatusRejection, hashAlg: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			der, err := hex.DecodeString(tt.der)
			require.NoError(t, err)
			content, err := decodeCertConfirmContent(der)
			require.NoError(t, err)
			require.Len(t, content, 1)
			status, err := content[0].StatusInfo()
			require.NoError(t, err)
			require.Equal(t, tt.status, status.Status)
			if tt.name == "rejection with only failInfo" {
				require.Equal(t, 1, status.FailInfo.At(0))
			}
			require.Equal(t, tt.hashAlg, len(content[0].HashAlg.Algorithm) != 0)
			encoded, err := asn1.Marshal(content)
			require.NoError(t, err)
			require.Equal(t, der, encoded)
		})
	}
	for _, derHex := range []string{
		"30293027" + base + "0500",                               // Unknown optional field.
		"30383036" + base + "a00d300b06096086480165030402010500", // Trailing field.
		"30293027" + base + "3000",                               // Status without a required status value.
	} {
		der, err := hex.DecodeString(derHex)
		require.NoError(t, err)
		_, err = decodeCertConfirmContent(der)
		require.Error(t, err)
	}
}

func TestCertificateConfirmationHash(t *testing.T) {
	t.Parallel()
	der := []byte("exact certificate DER bytes")
	sha1Hash := sha1.Sum(der)
	sha3Hash := sha3.Sum256(der)
	sha256Hash, sha512Hash := sha256.Sum256(der), sha512.Sum512(der)
	for _, tt := range []struct {
		name      string
		signature x509.SignatureAlgorithm
		want      []byte
		explicit  bool
	}{
		{name: "RSA SHA1", signature: x509.SHA1WithRSA, want: sha1Hash[:]},
		{name: "ECDSA SHA1", signature: x509.ECDSAWithSHA1, want: sha1Hash[:]},
		{name: "RSA", signature: x509.SHA256WithRSA, want: sha256Hash[:]},
		{name: "PSS", signature: x509.SHA256WithRSAPSS, want: sha256Hash[:]},
		{name: "Ed25519", signature: x509.PureEd25519, want: sha512Hash[:]},
		{name: "SHA3", signature: x509.ECDSAWithSHA3256, want: sha3Hash[:]},
		{name: "SHAKE", signature: x509.SHAKE128WithRSAPSS, want: sha3.SumSHAKE128(der, iogocrypto.SHAKE128.Size())},
		{name: "MLDSA", signature: x509.MLDSA44, want: sha256Hash[:], explicit: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cert := &x509.Certificate{Raw: der, SignatureAlgorithm: tt.signature}
			algorithm, explicit, err := CertificateHashAlgorithm(cert)
			require.NoError(t, err)
			require.Equal(t, tt.explicit, explicit)
			hash, err := CertificateHash(cert, algorithm)
			require.NoError(t, err)
			require.Equal(t, tt.want, hash)
		})
	}
	cert := &x509.Certificate{Raw: der, SignatureAlgorithm: x509.SHA256WithRSA}
	explicitHash, err := CertificateHash(cert, pkiutil.AlgorithmIdentifier{Algorithm: oids.OidASN1SHA512})
	require.NoError(t, err)
	require.Equal(t, sha512Hash[:], explicitHash)
	_, err = CertificateHash(&x509.Certificate{Raw: der, SignatureAlgorithm: x509.PureEd25519}, pkiutil.AlgorithmIdentifier{Algorithm: oids.OidASN1SHA256})
	require.Error(t, err)
	explicitHash, err = CertificateHash(cert, pkiutil.AlgorithmIdentifier{Algorithm: oids.OidASN1SHA1})
	require.NoError(t, err)
	require.Equal(t, sha1Hash[:], explicitHash)
}

func TestConfirmationNegotiationExtensions(t *testing.T) {
	t.Parallel()
	info := InfoTypeAndValue{InfoType: oids.OidCMPImplicitConfirm, InfoValue: asn1.RawValue{FullBytes: asn1.NullBytes}}
	implicit, err := ImplicitConfirmation(PKIHeader{GeneralInfo: []InfoTypeAndValue{info}})
	require.NoError(t, err)
	require.True(t, implicit)
	_, err = ImplicitConfirmation(PKIHeader{GeneralInfo: []InfoTypeAndValue{info, info}})
	require.Error(t, err)
	deadline := time.Now().UTC().Truncate(time.Second)
	encoded, err := asn1.MarshalWithParams(deadline, "generalized")
	require.NoError(t, err)
	actual, err := ConfirmationDeadline(PKIHeader{GeneralInfo: []InfoTypeAndValue{{InfoType: oids.OidCMPConfirmWaitTime, InfoValue: asn1.RawValue{FullBytes: encoded}}}})
	require.NoError(t, err)
	require.True(t, deadline.Equal(actual))
}
