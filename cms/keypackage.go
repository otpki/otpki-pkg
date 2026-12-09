package cms

import (
	"bytes"
	"crypto"
	stdx509 "crypto/x509"
	"encoding/asn1"
	"fmt"

	"github.com/otpki/iogo/crypto/x509"
	"github.com/otpki/otpki-pkg/oids"
	"github.com/otpki/otpki-pkg/pkiutil"
	"github.com/smallstep/pkcs7"
)

type asymmetricKey struct {
	Version    int
	Algorithm  pkiutil.AlgorithmIdentifier
	PrivateKey []byte
	Attributes asn1.RawValue  `asn1:"optional,tag:0"`
	PublicKey  asn1.BitString `asn1:"optional,tag:1"`
}

// SignKeyPackage signs an RFC 5958 key package with the KGA/CA credential.
// The result is DER SignedData, without an outer ContentInfo wrapper.
func SignKeyPackage(key crypto.Signer, cert *x509.Certificate, signer crypto.Signer, chain []*x509.Certificate) ([]byte, error) {
	if key == nil || cert == nil || signer == nil {
		return nil, fmt.Errorf("missing key package signing credential")
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	defer clear(der)
	var k asymmetricKey
	if err = decode(der, &k); err != nil {
		return nil, err
	}
	spki, err := pkiutil.SubjectPublicKeyInfoFromPublicKey(key.Public())
	if err != nil {
		return nil, err
	}
	k.Version = 1
	k.PublicKey = spki.SubjectPublicKey
	packageDER, err := asn1.Marshal([]asymmetricKey{k})
	if err != nil {
		return nil, err
	}
	defer clear(packageDER)
	sd, err := pkcs7.NewSignedData(packageDER)
	if err != nil {
		return nil, err
	}
	sd.GetSignedData().Version = 3
	sd.GetSignedData().ContentInfo.ContentType = oids.OidAsymmetricKeyPackage
	sd.SetDigestAlgorithm(oids.OidASN1SHA256)
	stdCert, err := stdx509.ParseCertificate(cert.Raw)
	if err != nil {
		return nil, err
	}
	if err = sd.AddSigner(stdCert, signer, pkcs7.SignerInfoConfig{}); err != nil {
		return nil, err
	}
	for _, c := range chain {
		if c != nil && !bytes.Equal(c.Raw, cert.Raw) {
			stdParent, err := stdx509.ParseCertificate(c.Raw)
			if err != nil {
				return nil, err
			}
			sd.AddCertificate(stdParent)
		}
	}
	signed, err := sd.Finish()
	if err != nil {
		return nil, err
	}
	var ci contentInfo
	if err = decode(signed, &ci); err != nil {
		return nil, err
	}
	return ci.Content.Bytes, nil
}

// VerifyKeyPackage checks a KGA/CA certificate pin when supplied and checks the
// generated private key and package public key against the issued certificate.
// A nil pin is only appropriate when an enclosing authenticated MAC authorizes
// the KGA; embedded certificates alone never establish trust.
func VerifyKeyPackage(der []byte, trusted, issued *x509.Certificate) (crypto.Signer, error) {
	if issued == nil {
		return nil, fmt.Errorf("missing trusted KGA or issued certificate")
	}
	ci := contentInfo{
		ContentType: oids.OidContentTypeSignedData,
		Content: asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        0,
			IsCompound: true,
			Bytes:      der,
		},
	}
	wrapped, err := asn1.Marshal(ci)
	if err != nil {
		return nil, err
	}
	sd, err := pkcs7.Parse(wrapped)
	if err != nil {
		return nil, err
	}
	defer clear(sd.Content)
	signer := sd.GetOnlySigner()
	if signer == nil || (trusted != nil && !bytes.Equal(signer.Raw, trusted.Raw)) {
		return nil, fmt.Errorf("key package signer does not match trusted KGA")
	}
	if err = sd.Verify(); err != nil {
		return nil, err
	}
	var wire struct {
		Version      int
		Digests      []asn1.RawValue `asn1:"set"`
		Content      contentInfo
		Certificates asn1.RawValue   `asn1:"optional,tag:0"`
		CRLs         asn1.RawValue   `asn1:"optional,tag:1"`
		Signers      []asn1.RawValue `asn1:"set"`
	}
	if err = decode(der, &wire); err != nil {
		return nil, err
	}
	if wire.Version != 3 || !wire.Content.ContentType.Equal(oids.OidAsymmetricKeyPackage) {
		return nil, fmt.Errorf("invalid key package content type or version")
	}
	var keys []asymmetricKey
	if err = decode(sd.Content, &keys); err != nil {
		return nil, err
	}
	if len(keys) != 1 || keys[0].Version != 1 {
		return nil, fmt.Errorf("expected one v2 asymmetric key")
	}
	k := keys[0]
	expected, err := pkiutil.SubjectPublicKeyInfoFromPublicKey(issued.PublicKey)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(k.PublicKey.Bytes, expected.SubjectPublicKey.Bytes) || k.PublicKey.BitLength != expected.SubjectPublicKey.BitLength {
		return nil, fmt.Errorf("key package public key mismatch")
	}
	k.Version = 0
	k.PublicKey = asn1.BitString{}
	k.Attributes = asn1.RawValue{}
	pkcs8, err := asn1.Marshal(k)
	if err != nil {
		return nil, err
	}
	defer clear(pkcs8)
	parsed, err := x509.ParsePKCS8PrivateKey(pkcs8)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("unsupported generated private key")
	}
	pub, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(pub, issued.RawSubjectPublicKeyInfo) {
		return nil, fmt.Errorf("generated key does not match issued certificate")
	}
	return key, nil
}
