package crmf

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"encoding/asn1"
	"fmt"

	"github.com/otpki/iogo/crypto/x509"
	"github.com/otpki/otpki-pkg/oids"
	"github.com/otpki/otpki-pkg/pkiutil"
)

// EncryptedValue is the legacy encrypted-value structure from RFC 4211.
type EncryptedValue struct {
	IntendedAlg pkiutil.AlgorithmIdentifier `asn1:"optional,tag:0"`
	SymmAlg     pkiutil.AlgorithmIdentifier `asn1:"optional,tag:1"`
	EncSymmKey  asn1.BitString              `asn1:"optional,tag:2"`
	KeyAlg      pkiutil.AlgorithmIdentifier `asn1:"optional,tag:3"`
	ValueHint   []byte                      `asn1:"optional,tag:4"`
	EncValue    asn1.BitString
}

const encryptedValueKeySize = 32

// EncryptPrivateKey encrypts PKCS#8 for CMP v2 using RSA key transport and
// AES-256-CBC. CMP message protection must authenticate the resulting value.
func EncryptPrivateKey(key crypto.Signer, recipient *x509.Certificate) ([]byte, error) {
	if key == nil || recipient == nil {
		return nil, fmt.Errorf("private key and encryption certificate are required")
	}
	plaintext, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	defer clear(plaintext)
	spki, err := pkiutil.SubjectPublicKeyInfoFromPublicKey(key.Public())
	if err != nil {
		return nil, err
	}
	return encryptValue(plaintext, spki.Algorithm, recipient)
}

// EncryptValue encrypts authenticated protocol data using legacy EncryptedValue.
func EncryptValue(plaintext []byte, recipient *x509.Certificate) ([]byte, error) {
	return encryptValue(plaintext, pkiutil.AlgorithmIdentifier{}, recipient)
}

func encryptValue(plaintext []byte, intended pkiutil.AlgorithmIdentifier, recipient *x509.Certificate) ([]byte, error) {
	if recipient == nil {
		return nil, fmt.Errorf("encryption certificate is required")
	}
	pub, ok := recipient.PublicKey.(*rsa.PublicKey)
	if !ok || (recipient.KeyUsage != 0 && recipient.KeyUsage&x509.KeyUsageKeyEncipherment == 0) {
		return nil, fmt.Errorf("EncryptedValue requires an RSA key-encipherment certificate")
	}
	var err error
	cek, iv := make([]byte, encryptedValueKeySize), make([]byte, aes.BlockSize)
	if _, err = rand.Read(cek); err != nil {
		return nil, err
	}
	defer clear(cek)
	if _, err = rand.Read(iv); err != nil {
		return nil, err
	}
	// RFC 4210 clients, including OpenSSL, use PKCS#1 v1.5 for legacy transport.
	wrapped, err := rsa.EncryptPKCS1v15(rand.Reader, pub, cek) //nolint:staticcheck // Required for CMP v2 EncryptedValue interoperability; v3 uses RSA-OAEP.
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	padding := aes.BlockSize - len(plaintext)%aes.BlockSize
	padded := append(bytes.Clone(plaintext), bytes.Repeat([]byte{byte(padding)}, padding)...)
	defer clear(padded)
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)
	ivDER, err := asn1.Marshal(iv)
	if err != nil {
		return nil, err
	}
	return asn1.Marshal(EncryptedValue{
		IntendedAlg: intended,
		SymmAlg: pkiutil.AlgorithmIdentifier{
			Algorithm:  oids.OidAES256CBC,
			Parameters: asn1.RawValue{FullBytes: ivDER},
		},
		EncSymmKey: asn1.BitString{Bytes: wrapped, BitLength: len(wrapped) * 8},
		KeyAlg:     pkiutil.AlgorithmIdentifier{Algorithm: oids.OidRSAEncryption, Parameters: asn1.NullRawValue},
		EncValue:   asn1.BitString{Bytes: ciphertext, BitLength: len(ciphertext) * 8},
	})
}

// DecryptPrivateKey decrypts an authenticated CMP v2 EncryptedValue and checks
// the recovered key against the issued certificate. Call only after verifying
// the enclosing CMP message's protection and transaction binding.
func DecryptPrivateKey(der []byte, key crypto.Decrypter, issued *x509.Certificate) (crypto.Signer, error) {
	if key == nil || issued == nil {
		return nil, fmt.Errorf("decryption key and issued certificate are required")
	}
	plaintext, err := DecryptValue(der, key)
	if err != nil {
		return nil, err
	}
	defer clear(plaintext)
	var value EncryptedValue
	if _, err = asn1.Unmarshal(der, &value); err != nil {
		return nil, err
	}
	parsed, err := x509.ParsePKCS8PrivateKey(plaintext)
	if err != nil {
		return nil, err
	}
	signer, ok := parsed.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("unsupported generated private key")
	}
	spki, err := pkiutil.SubjectPublicKeyInfoFromPublicKey(signer.Public())
	if err != nil {
		return nil, err
	}
	if len(value.IntendedAlg.Algorithm) > 0 && !value.IntendedAlg.Algorithm.Equal(spki.Algorithm.Algorithm) {
		return nil, fmt.Errorf("EncryptedValue intended algorithm does not match private key")
	}
	public, err := x509.MarshalPKIXPublicKey(signer.Public())
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(public, issued.RawSubjectPublicKeyInfo) {
		return nil, fmt.Errorf("generated key does not match issued certificate")
	}
	return signer, nil
}

// DecryptValue decrypts a legacy value after the enclosing protocol is authenticated.
func DecryptValue(der []byte, key crypto.Decrypter) ([]byte, error) {
	if key == nil {
		return nil, fmt.Errorf("decryption key is required")
	}
	var value EncryptedValue
	rest, err := asn1.Unmarshal(der, &value)
	if err != nil || len(rest) != 0 {
		return nil, fmt.Errorf("invalid EncryptedValue")
	}
	var iv []byte
	rest, err = asn1.Unmarshal(value.SymmAlg.Parameters.FullBytes, &iv)
	if err != nil || len(rest) != 0 || len(iv) != aes.BlockSize ||
		!value.SymmAlg.Algorithm.Equal(oids.OidAES256CBC) || !value.KeyAlg.Algorithm.Equal(oids.OidRSAEncryption) ||
		len(value.EncSymmKey.Bytes) == 0 || value.EncSymmKey.BitLength != len(value.EncSymmKey.Bytes)*8 ||
		len(value.EncValue.Bytes) == 0 || value.EncValue.BitLength != len(value.EncValue.Bytes)*8 || len(value.EncValue.Bytes)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("unsupported EncryptedValue parameters")
	}
	cek, err := key.Decrypt(rand.Reader, value.EncSymmKey.Bytes, &rsa.PKCS1v15DecryptOptions{SessionKeyLen: encryptedValueKeySize}) //nolint:staticcheck // Required for CMP v2 EncryptedValue interoperability; v3 uses RSA-OAEP.
	if err != nil {
		return nil, fmt.Errorf("decrypt EncryptedValue: %w", err)
	}
	defer clear(cek)
	if len(cek) != encryptedValueKeySize {
		return nil, fmt.Errorf("invalid EncryptedValue key length")
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	plaintext := make([]byte, len(value.EncValue.Bytes))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plaintext, value.EncValue.Bytes)
	padding := int(plaintext[len(plaintext)-1])
	if padding < 1 || padding > aes.BlockSize || !bytes.Equal(plaintext[len(plaintext)-padding:], bytes.Repeat([]byte{byte(padding)}, padding)) {
		clear(plaintext)
		return nil, fmt.Errorf("invalid EncryptedValue padding")
	}
	return plaintext[:len(plaintext)-padding], nil
}
