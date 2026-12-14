// Package cms implements CMS encrypted delivery shared by PKI protocols.
package cms

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509/pkix"
	"encoding/asn1"
	"fmt"
	"math/big"

	"github.com/otpki/iogo/crypto/x509"
	"github.com/otpki/otpki-pkg/oids"
	"golang.org/x/crypto/pbkdf2"
)

const (
	contentKeySize        = 32
	passwordIterations    = 100_000
	maxPasswordIterations = 1_000_000
)

type contentInfo struct {
	ContentType asn1.ObjectIdentifier
	Content     asn1.RawValue `asn1:"explicit,tag:0"`
}
type encryptedContentInfo struct {
	ContentType asn1.ObjectIdentifier
	Algorithm   pkix.AlgorithmIdentifier
	Content     []byte `asn1:"optional,tag:0"`
}
type envelopedData struct {
	Version          int
	Recipients       []asn1.RawValue `asn1:"set"`
	EncryptedContent encryptedContentInfo
}
type issuerAndSerial struct {
	Issuer asn1.RawValue
	Serial *big.Int
}
type keyTransport struct {
	Version   int
	Recipient issuerAndSerial
	Algorithm pkix.AlgorithmIdentifier
	Key       []byte
}
type passwordRecipient struct {
	Version   int
	KDF       pkix.AlgorithmIdentifier `asn1:"optional,tag:0"`
	Algorithm pkix.AlgorithmIdentifier
	Key       []byte
}
type passwordKDF struct {
	Salt       []byte
	Iterations int
	KeyLength  int                      `asn1:"optional"`
	PRF        pkix.AlgorithmIdentifier `asn1:"optional"`
}
type oaepParameters struct {
	Hash pkix.AlgorithmIdentifier `asn1:"explicit,tag:0"`
	MGF  pkix.AlgorithmIdentifier `asn1:"explicit,tag:1"`
}

// Encrypt returns DER EnvelopedData (without a ContentInfo wrapper). Exactly
// one of recipient or password must be supplied. Each call generates a fresh
// content key, IV, and, for password recipients, an independent PBKDF2 salt.
func Encrypt(content []byte, contentType asn1.ObjectIdentifier, recipient *x509.Certificate, password []byte) ([]byte, error) {
	if (recipient != nil) == (len(password) > 0) {
		return nil, fmt.Errorf("select one CMS recipient credential")
	}
	cek := randomBytes(contentKeySize)
	defer clear(cek)
	iv := randomBytes(aes.BlockSize)
	var ri asn1.RawValue
	version := 0
	if recipient != nil {
		if recipient.SerialNumber == nil || len(recipient.RawIssuer) == 0 {
			return nil, fmt.Errorf("invalid CMS recipient certificate")
		}
		if recipient.KeyUsage != 0 && recipient.KeyUsage&x509.KeyUsageKeyEncipherment == 0 {
			return nil, fmt.Errorf("CMS recipient does not allow key encipherment")
		}
		switch pub := recipient.PublicKey.(type) {
		case crypto.Encapsulator:
			var err error
			ri, err = encryptKEM(recipient, pub, cek)
			if err != nil {
				return nil, err
			}
			version = 3
		case *rsa.PublicKey:
			key, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, cek, nil)
			if err != nil {
				return nil, err
			}
			hash := pkix.AlgorithmIdentifier{Algorithm: oids.OidASN1SHA256, Parameters: asn1.NullRawValue}
			params := raw(oaepParameters{
				Hash: hash,
				MGF: pkix.AlgorithmIdentifier{
					Algorithm:  oids.OidMGF1,
					Parameters: raw(hash),
				},
			})
			ri = raw(keyTransport{
				Recipient: issuerAndSerial{
					Issuer: asn1.RawValue{FullBytes: recipient.RawIssuer},
					Serial: recipient.SerialNumber,
				},
				Algorithm: pkix.AlgorithmIdentifier{
					Algorithm:  oids.OidRSAESOAEP,
					Parameters: params,
				},
				Key: key,
			})
		default:
			return nil, fmt.Errorf("CMS recipient must support RSA key transport or ML-KEM")
		}
	} else {
		salt, wrapIV := randomBytes(16), randomBytes(aes.BlockSize)
		kek := pbkdf2.Key(password, salt, passwordIterations, contentKeySize, sha256.New)
		defer clear(kek)
		key, err := wrapPasswordKey(kek, wrapIV, cek)
		if err != nil {
			return nil, err
		}
		ri = raw(passwordRecipient{
			KDF: pkix.AlgorithmIdentifier{
				Algorithm: oids.OidPBKDF2,
				Parameters: raw(passwordKDF{
					Salt:       salt,
					Iterations: passwordIterations,
					PRF: pkix.AlgorithmIdentifier{
						Algorithm:  oids.OidHMACWithSHA256,
						Parameters: asn1.NullRawValue,
					},
				}),
			},
			Algorithm: pkix.AlgorithmIdentifier{
				Algorithm: oids.OidPWRIKEK,
				Parameters: raw(pkix.AlgorithmIdentifier{
					Algorithm:  oids.OidAES256CBC,
					Parameters: raw(wrapIV),
				}),
			},
			Key: key,
		})
		ri.Class, ri.Tag = asn1.ClassContextSpecific, 3
		ri.FullBytes = nil
		version = 3 // RFC 5652: PasswordRecipientInfo requires EnvelopedData v3.
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	pad := aes.BlockSize - len(content)%aes.BlockSize
	padded := append(bytes.Clone(content), bytes.Repeat([]byte{byte(pad)}, pad)...)
	defer clear(padded)
	encrypted := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(encrypted, padded)
	return asn1.Marshal(envelopedData{
		Version:    version,
		Recipients: []asn1.RawValue{ri},
		EncryptedContent: encryptedContentInfo{
			ContentType: contentType,
			Algorithm: pkix.AlgorithmIdentifier{
				Algorithm:  oids.OidAES256CBC,
				Parameters: raw(iv),
			},
			Content: encrypted,
		},
	})
}

// Decrypt decrypts a single-recipient EnvelopedData. Callers must authenticate
// the containing protocol message and any signed payload before using content.
func Decrypt(der []byte, recipient *x509.Certificate, key crypto.PrivateKey, password []byte) ([]byte, asn1.ObjectIdentifier, error) {
	var ed envelopedData
	if err := decode(der, &ed); err != nil {
		return nil, nil, err
	}
	if len(ed.Recipients) != 1 {
		return nil, nil, fmt.Errorf("expected one CMS recipient")
	}
	ri := ed.Recipients[0]
	var cek []byte
	var err error
	switch {
	case ri.Class == asn1.ClassUniversal && ri.Tag == asn1.TagSequence:
		if key == nil || len(password) > 0 {
			return nil, nil, fmt.Errorf("missing CMS recipient key")
		}
		var kt keyTransport
		if err = decode(ri.FullBytes, &kt); err != nil {
			return nil, nil, err
		}
		if ed.Version != 0 ||
			kt.Version != 0 ||
			kt.Recipient.Serial == nil ||
			(recipient != nil && (recipient.SerialNumber == nil || !bytes.Equal(kt.Recipient.Issuer.FullBytes, recipient.RawIssuer) || kt.Recipient.Serial.Cmp(recipient.SerialNumber) != 0)) {
			return nil, nil, fmt.Errorf("CMS recipient mismatch")
		}
		var params oaepParameters
		if !kt.Algorithm.Algorithm.Equal(oids.OidRSAESOAEP) ||
			decode(kt.Algorithm.Parameters.FullBytes, &params) != nil ||
			!params.Hash.Algorithm.Equal(oids.OidASN1SHA256) ||
			!params.MGF.Algorithm.Equal(oids.OidMGF1) {
			return nil, nil, fmt.Errorf("unsupported CMS key transport")
		}
		var mgfHash pkix.AlgorithmIdentifier
		if decode(params.MGF.Parameters.FullBytes, &mgfHash) != nil || !mgfHash.Algorithm.Equal(oids.OidASN1SHA256) {
			return nil, nil, fmt.Errorf("unsupported OAEP mask hash")
		}
		decrypter, ok := key.(crypto.Decrypter)
		if !ok {
			return nil, nil, fmt.Errorf("CMS recipient key cannot decrypt")
		}
		cek, err = decrypter.Decrypt(rand.Reader, kt.Key, &rsa.OAEPOptions{Hash: crypto.SHA256})
	case ri.Class == asn1.ClassContextSpecific && ri.Tag == 4:
		private, ok := key.(crypto.Decapsulator)
		if !ok || ed.Version != 3 || len(password) != 0 {
			return nil, nil, fmt.Errorf("missing CMS KEM recipient key")
		}
		cek, err = decryptKEM(ri, recipient, private)
	case ri.Class == asn1.ClassContextSpecific && ri.Tag == 3:
		if len(password) == 0 || key != nil {
			return nil, nil, fmt.Errorf("missing CMS password")
		}
		ri.Class, ri.Tag, ri.FullBytes = asn1.ClassUniversal, asn1.TagSequence, nil
		var pw passwordRecipient
		if err = decode(mustMarshal(ri), &pw); err != nil {
			return nil, nil, err
		}
		var kdf passwordKDF
		if ed.Version != 3 ||
			pw.Version != 0 ||
			!pw.KDF.Algorithm.Equal(oids.OidPBKDF2) ||
			decode(pw.KDF.Parameters.FullBytes, &kdf) != nil ||
			kdf.Iterations <= 0 ||
			kdf.Iterations > maxPasswordIterations ||
			len(kdf.Salt) < 8 ||
			len(kdf.Salt) > 1024 ||
			(kdf.KeyLength != 0 && kdf.KeyLength != contentKeySize) ||
			!kdf.PRF.Algorithm.Equal(oids.OidHMACWithSHA256) {
			return nil, nil, fmt.Errorf("unsupported CMS password derivation")
		}
		var wrap pkix.AlgorithmIdentifier
		var iv []byte
		if !pw.Algorithm.Algorithm.Equal(oids.OidPWRIKEK) ||
			decode(pw.Algorithm.Parameters.FullBytes, &wrap) != nil ||
			!wrap.Algorithm.Equal(oids.OidAES256CBC) ||
			decode(wrap.Parameters.FullBytes, &iv) != nil ||
			len(iv) != aes.BlockSize {
			return nil, nil, fmt.Errorf("unsupported CMS password wrap")
		}
		kek := pbkdf2.Key(password, kdf.Salt, kdf.Iterations, contentKeySize, sha256.New)
		defer clear(kek)
		cek, err = unwrapPasswordKey(kek, iv, pw.Key)
	default:
		return nil, nil, fmt.Errorf("unsupported CMS recipient")
	}
	if err != nil {
		return nil, nil, err
	}
	defer clear(cek)
	var iv []byte
	eci := ed.EncryptedContent
	if len(cek) != contentKeySize ||
		!eci.Algorithm.Algorithm.Equal(oids.OidAES256CBC) ||
		decode(eci.Algorithm.Parameters.FullBytes, &iv) != nil ||
		len(iv) != aes.BlockSize ||
		len(eci.Content) == 0 ||
		len(eci.Content)%aes.BlockSize != 0 {
		return nil, nil, fmt.Errorf("invalid CMS content encryption")
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, nil, err
	}
	out := make([]byte, len(eci.Content))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, eci.Content)
	pad := int(out[len(out)-1])
	if pad < 1 || pad > aes.BlockSize || !bytes.Equal(out[len(out)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		clear(out)
		return nil, nil, fmt.Errorf("invalid CMS content padding")
	}
	return out[:len(out)-pad], eci.ContentType, nil
}

func randomBytes(n int) []byte { b := make([]byte, n); _, _ = rand.Read(b); return b }
func raw(v any) asn1.RawValue {
	var r asn1.RawValue
	_, _ = asn1.Unmarshal(mustMarshal(v), &r)
	return r
}

func mustMarshal(v any) []byte {
	b, err := asn1.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func decode(b []byte, v any) error {
	rest, err := asn1.Unmarshal(b, v)
	if err != nil {
		return err
	}
	if len(rest) != 0 {
		return fmt.Errorf("trailing CMS data")
	}
	return nil
}

// RFC 3211 wraps the formatted CEK using two continuous CBC passes.
func wrapPasswordKey(kek, iv, cek []byte) ([]byte, error) {
	if len(cek) != contentKeySize {
		return nil, fmt.Errorf("invalid content key size")
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	n := ((len(cek) + 4 + aes.BlockSize - 1) / aes.BlockSize) * aes.BlockSize
	out := randomBytes(n)
	out[0] = contentKeySize
	copy(out[4:], cek)
	for i := range 3 {
		out[i+1] = ^cek[i]
	}
	mode := cipher.NewCBCEncrypter(block, iv)
	mode.CryptBlocks(out, out)
	mode.CryptBlocks(out, out)
	return out, nil
}

func unwrapPasswordKey(kek, iv, wrapped []byte) ([]byte, error) {
	if len(wrapped) < 2*aes.BlockSize || len(wrapped)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("invalid password wrapped key")
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	out := bytes.Clone(wrapped)
	defer clear(out)
	last := len(out) - aes.BlockSize
	cipher.NewCBCDecrypter(block, wrapped[last-aes.BlockSize:last]).CryptBlocks(out[last:], wrapped[last:])
	cipher.NewCBCDecrypter(block, out[last:]).CryptBlocks(out[:last], wrapped[:last])
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, out)
	n := int(out[0])
	if n != contentKeySize || n > len(out)-4 {
		return nil, fmt.Errorf("invalid password wrapped key")
	}
	for i := range 3 {
		if out[i+1] != ^out[i+4] {
			return nil, fmt.Errorf("invalid password wrapped key")
		}
	}
	return bytes.Clone(out[4 : 4+n]), nil
}
