package cms

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"fmt"

	"github.com/otpki/iogo/crypto/x509"
	"github.com/otpki/otpki-pkg/oids"
	"github.com/otpki/otpki-pkg/pkiutil"
)

type otherRecipient struct {
	Type  asn1.ObjectIdentifier
	Value asn1.RawValue
}

type kemRecipient struct {
	Version    int
	Recipient  asn1.RawValue
	KEM        pkix.AlgorithmIdentifier
	Ciphertext []byte
	KDF        pkix.AlgorithmIdentifier
	KeyLength  int
	UKM        []byte `asn1:"optional,explicit,tag:0"`
	Wrap       pkix.AlgorithmIdentifier
	Key        []byte
}

type kemOtherInfo struct {
	Wrap      pkix.AlgorithmIdentifier
	KeyLength int
	UKM       []byte `asn1:"optional,explicit,tag:0"`
}

func encryptKEM(recipient *x509.Certificate, pub crypto.Encapsulator, cek []byte) (asn1.RawValue, error) {
	spki, err := pkiutil.SubjectPublicKeyInfoFromPublicKey(pub)
	if err != nil {
		return asn1.RawValue{}, err
	}
	ss, ct := pub.Encapsulate()
	defer clear(ss)
	info := kemOtherInfo{Wrap: pkix.AlgorithmIdentifier{Algorithm: oids.OidAES256Wrap}, KeyLength: contentKeySize}
	kek, err := hkdf.Key(sha256.New, ss, nil, string(mustMarshal(info)), contentKeySize)
	if err != nil {
		return asn1.RawValue{}, err
	}
	defer clear(kek)
	wrapped, err := wrapKEMKey(kek, cek, false)
	if err != nil {
		return asn1.RawValue{}, err
	}
	value := kemRecipient{
		Recipient: raw(issuerAndSerial{
			Issuer: asn1.RawValue{FullBytes: recipient.RawIssuer},
			Serial: recipient.SerialNumber,
		}),
		KEM:        pkix.AlgorithmIdentifier{Algorithm: spki.Algorithm.Algorithm},
		Ciphertext: ct,
		KDF:        pkix.AlgorithmIdentifier{Algorithm: oids.OidHKDFSHA256},
		KeyLength:  contentKeySize,
		Wrap:       info.Wrap,
		Key:        wrapped,
	}
	ri := raw(otherRecipient{Type: oids.OidORIKEM, Value: raw(value)})
	ri.Class, ri.Tag, ri.FullBytes = asn1.ClassContextSpecific, 4, nil
	return ri, nil
}

func decryptKEM(ri asn1.RawValue, recipient *x509.Certificate, key crypto.Decapsulator) ([]byte, error) {
	ri.Class, ri.Tag, ri.FullBytes = asn1.ClassUniversal, asn1.TagSequence, nil
	var other otherRecipient
	if decode(mustMarshal(ri), &other) != nil || !other.Type.Equal(oids.OidORIKEM) {
		return nil, fmt.Errorf("unsupported CMS other recipient")
	}
	var value kemRecipient
	if decode(other.Value.FullBytes, &value) != nil {
		return nil, fmt.Errorf("invalid CMS KEM recipient")
	}
	spki, err := pkiutil.SubjectPublicKeyInfoFromPublicKey(key.Encapsulator())
	if err != nil {
		return nil, err
	}
	if value.Version != 0 ||
		!value.KEM.Algorithm.Equal(spki.Algorithm.Algorithm) ||
		len(value.KEM.Parameters.FullBytes) != 0 ||
		!value.KDF.Algorithm.Equal(oids.OidHKDFSHA256) ||
		len(value.KDF.Parameters.FullBytes) != 0 ||
		value.KeyLength != contentKeySize ||
		!value.Wrap.Algorithm.Equal(oids.OidAES256Wrap) ||
		len(value.Wrap.Parameters.FullBytes) != 0 ||
		len(value.UKM) > 1024 {
		return nil, fmt.Errorf("unsupported CMS KEM parameters")
	}
	if recipient != nil {
		if value.Recipient.Class == asn1.ClassContextSpecific && value.Recipient.Tag == 0 {
			if !bytes.Equal(value.Recipient.Bytes, recipient.SubjectKeyId) {
				return nil, fmt.Errorf("CMS recipient mismatch")
			}
		} else {
			var rid issuerAndSerial
			if decode(value.Recipient.FullBytes, &rid) != nil || rid.Serial == nil ||
				recipient.SerialNumber == nil || rid.Serial.Cmp(recipient.SerialNumber) != 0 ||
				!bytes.Equal(rid.Issuer.FullBytes, recipient.RawIssuer) {
				return nil, fmt.Errorf("CMS recipient mismatch")
			}
		}
	}
	ss, err := key.Decapsulate(value.Ciphertext)
	if err != nil {
		return nil, err
	}
	defer clear(ss)
	info := kemOtherInfo{Wrap: value.Wrap, KeyLength: value.KeyLength, UKM: value.UKM}
	kek, err := hkdf.Key(sha256.New, ss, nil, string(mustMarshal(info)), contentKeySize)
	if err != nil {
		return nil, err
	}
	defer clear(kek)
	return wrapKEMKey(kek, value.Key, true)
}

// RFC 3394 AES key wrap; only a 256-bit content key is used here.
func wrapKEMKey(kek, input []byte, unwrap bool) ([]byte, error) {
	const rounds = 6
	const integrity = 0xa6a6a6a6a6a6a6a6
	expected := contentKeySize
	if unwrap {
		expected += 8
	}
	if len(input) != expected {
		return nil, fmt.Errorf("invalid wrapped key length")
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	var a uint64 = integrity
	data := bytes.Clone(input)
	if unwrap {
		a = binary.BigEndian.Uint64(data[:8])
		data = data[8:]
	}
	const n = contentKeySize / 8
	var buffer [aes.BlockSize]byte
	for round := range uint64(rounds) {
		for index := range uint64(n) {
			j, i := round, index
			if unwrap {
				j, i = rounds-1-round, n-1-index
			}
			t := n*j + i + 1
			if unwrap {
				binary.BigEndian.PutUint64(buffer[:8], a^t)
			} else {
				binary.BigEndian.PutUint64(buffer[:8], a)
			}
			copy(buffer[8:], data[i*8:(i+1)*8])
			if unwrap {
				block.Decrypt(buffer[:], buffer[:])
				a = binary.BigEndian.Uint64(buffer[:8])
			} else {
				block.Encrypt(buffer[:], buffer[:])
				a = binary.BigEndian.Uint64(buffer[:8]) ^ t
			}
			copy(data[i*8:(i+1)*8], buffer[8:])
		}
	}
	if unwrap {
		if a != integrity {
			clear(data)
			return nil, fmt.Errorf("CMS key wrap integrity failed")
		}
		return data, nil
	}
	result := make([]byte, len(data)+8)
	binary.BigEndian.PutUint64(result[:8], a)
	copy(result[8:], data)
	return result, nil
}
