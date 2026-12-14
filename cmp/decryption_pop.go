package cmp

import (
	"bytes"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"fmt"
	"math/big"

	"github.com/otpki/iogo/crypto/x509"
	"github.com/otpki/otpki-pkg/cms"
	"github.com/otpki/otpki-pkg/crmf"
	"github.com/otpki/otpki-pkg/oids"
	"github.com/otpki/otpki-pkg/pkiutil"
)

// EncryptForPOP returns the version-specific EncryptedKey choice, without its
// enclosing privateKey, encryptedCert, or encryptedRand field wrapper.
func EncryptForPOP(content []byte, recipient *x509.Certificate, version int) (asn1.RawValue, error) {
	if version == VersionCMP2000 {
		der, err := crmf.EncryptValue(content, recipient)
		return asn1.RawValue{FullBytes: der}, err
	}
	if version != VersionCMP2021 {
		return asn1.RawValue{}, fmt.Errorf("unsupported CMP encryption version")
	}
	der, err := cms.Encrypt(content, oids.OidContentTypeData, recipient, nil)
	if err != nil {
		return asn1.RawValue{}, err
	}
	var value asn1.RawValue
	if _, err = asn1.Unmarshal(der, &value); err != nil {
		return asn1.RawValue{}, err
	}
	value.Class, value.Tag, value.FullBytes = asn1.ClassContextSpecific, 0, nil
	return value, nil
}

// DecryptForPOP uses the key bound to the certificate request; RFC 9810 allows
// ignoring the recipient ID when that certificate has not yet been decrypted.
func DecryptForPOP(value asn1.RawValue, key crypto.PrivateKey, version int) ([]byte, error) {
	if version == VersionCMP2000 {
		if value.Class != asn1.ClassUniversal || value.Tag != asn1.TagSequence {
			return nil, fmt.Errorf("CMP v2 requires EncryptedValue")
		}
		decrypter, ok := key.(crypto.Decrypter)
		if !ok {
			return nil, fmt.Errorf("POP key cannot decrypt EncryptedValue")
		}
		return crmf.DecryptValue(value.FullBytes, decrypter)
	}
	if version != VersionCMP2021 || value.Class != asn1.ClassContextSpecific || value.Tag != 0 || !value.IsCompound {
		return nil, fmt.Errorf("invalid CMP encrypted POP value")
	}
	value.Class, value.Tag, value.FullBytes = asn1.ClassUniversal, asn1.TagSequence, nil
	der, err := asn1.Marshal(value)
	if err != nil {
		return nil, err
	}
	plain, contentType, err := cms.Decrypt(der, nil, key, nil)
	if err != nil {
		return nil, err
	}
	if !contentType.Equal(oids.OidContentTypeData) {
		clear(plain)
		return nil, fmt.Errorf("unexpected POP content type")
	}
	return plain, nil
}

func POPWitness(value *big.Int) []byte {
	if value == nil || value.Sign() < 0 {
		return nil
	}
	sum := sha256.Sum256(value.Bytes())
	return sum[:]
}

func BuildPOPChallenge(public crypto.PublicKey, id int, sender asn1.RawValue, version int) (Challenge, error) {
	value, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return Challenge{}, err
	}
	der, err := asn1.Marshal(Rand{Integer: value, Sender: sender})
	if err != nil {
		return Challenge{}, err
	}
	// RFC 9810 specifies a NULL-DN and certReqId for the challenge recipient.
	nullDN, err := asn1.Marshal([]asn1.RawValue{})
	if err != nil {
		return Challenge{}, err
	}
	recipient := &x509.Certificate{PublicKey: public, RawIssuer: nullDN, SerialNumber: big.NewInt(int64(id))}
	result := Challenge{OWF: pkiutil.AlgorithmIdentifier{Algorithm: oids.OidASN1SHA256}, Witness: POPWitness(value), Challenge: []byte{}}
	if version == VersionCMP2000 {
		// The legacy challenge encrypts Rand directly, rather than EncryptedValue.
		result.Challenge, err = encryptLegacyChallenge(public, der)
		return result, err
	}
	encrypted, err := EncryptForPOP(der, recipient, version)
	if err != nil {
		return Challenge{}, err
	}
	// encryptedRand carries EnvelopedData directly, not EncryptedKey's CHOICE.
	encrypted.Class, encrypted.Tag, encrypted.FullBytes = asn1.ClassUniversal, asn1.TagSequence, nil
	encoded, err := asn1.Marshal(encrypted)
	if err != nil {
		return Challenge{}, err
	}
	result.EncryptedRand = asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true, Bytes: encoded}
	return result, nil
}

func DecryptPOPChallenge(challenge Challenge, key crypto.PrivateKey, sender asn1.RawValue, version int) (*big.Int, error) {
	if !challenge.OWF.Algorithm.Equal(oids.OidASN1SHA256) {
		return nil, fmt.Errorf("unsupported POP challenge witness algorithm")
	}
	var plain []byte
	var err error
	if version == VersionCMP2000 {
		if len(challenge.EncryptedRand.Bytes) != 0 {
			return nil, fmt.Errorf("unexpected encryptedRand in CMP v2")
		}
		plain, err = decryptLegacyChallenge(key, challenge.Challenge)
	} else {
		if len(challenge.Challenge) != 0 || challenge.EncryptedRand.Class != asn1.ClassContextSpecific || challenge.EncryptedRand.Tag != 0 {
			return nil, fmt.Errorf("invalid encryptedRand challenge")
		}
		var envelope asn1.RawValue
		rest, parseErr := asn1.Unmarshal(challenge.EncryptedRand.Bytes, &envelope)
		if parseErr != nil || len(rest) != 0 || envelope.Class != asn1.ClassUniversal || envelope.Tag != asn1.TagSequence {
			return nil, fmt.Errorf("invalid POP envelope")
		}
		envelope.Class, envelope.Tag, envelope.FullBytes = asn1.ClassContextSpecific, 0, nil
		plain, err = DecryptForPOP(envelope, key, version)
	}
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	var value Rand
	rest, err := asn1.Unmarshal(plain, &value)
	if err != nil || len(rest) != 0 || value.Integer == nil || value.Integer.Sign() < 0 {
		return nil, fmt.Errorf("invalid POP challenge plaintext")
	}
	expected, err := asn1.Marshal(sender)
	if err != nil {
		return nil, err
	}
	actual, err := asn1.Marshal(value.Sender)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(expected, actual) || !hmac.Equal(POPWitness(value.Integer), challenge.Witness) {
		return nil, fmt.Errorf("POP challenge sender or witness mismatch")
	}
	return value.Integer, nil
}
