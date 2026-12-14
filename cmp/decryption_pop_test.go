package cmp_test

import (
	"crypto"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/rsa"
	"encoding/asn1"
	"math/big"
	"testing"

	"github.com/otpki/iogo/crypto/x509"
	"github.com/otpki/otpki-pkg/cmp"
	"github.com/otpki/otpki-pkg/crmf"
	"github.com/otpki/otpki-pkg/oids"
	"github.com/otpki/otpki-pkg/pkiutil"
	"github.com/stretchr/testify/require"
)

func TestDecryptionPOP(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	sender := asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 4, IsCompound: true, Bytes: []byte{0x30, 0}}
	for _, name := range []string{"RSA v2", "RSA v3", "ML-KEM-768", "ML-KEM-1024"} {
		t.Run(name, func(t *testing.T) {
			version := cmp.VersionCMP2021
			public := rsaKey.Public()
			var private crypto.PrivateKey = rsaKey
			if name == "RSA v2" {
				version = cmp.VersionCMP2000
			}
			switch name {
			case "ML-KEM-768":
				key, err := mlkem.GenerateKey768()
				require.NoError(t, err)
				public, private = key.EncapsulationKey(), key
			case "ML-KEM-1024":
				key, err := mlkem.GenerateKey1024()
				require.NoError(t, err)
				public, private = key.EncapsulationKey(), key
			}
			for _, method := range []crmf.SubsequentMessage{crmf.EncryptedCertificate, crmf.ChallengeResponse} {
				pop, err := crmf.BuildSubsequentPOP(method)
				require.NoError(t, err)
				got, present, err := crmf.SubsequentPOP(pop)
				require.NoError(t, err)
				require.True(t, present)
				require.Equal(t, method, got)
			}
			challenge, err := cmp.BuildPOPChallenge(public, 0, sender, version)
			require.NoError(t, err)
			value, err := cmp.DecryptPOPChallenge(challenge, private, sender, version)
			require.NoError(t, err)
			require.Equal(t, challenge.Witness, cmp.POPWitness(value))
			challenge.Witness[0] ^= 1
			_, err = cmp.DecryptPOPChallenge(challenge, private, sender, version)
			require.Error(t, err)
			cert := &x509.Certificate{PublicKey: public, RawIssuer: []byte{0x30, 0}, SerialNumber: big.NewInt(2)}
			encrypted, err := cmp.EncryptForPOP([]byte("issued certificate"), cert, version)
			require.NoError(t, err)
			encoded, err := asn1.Marshal(encrypted)
			require.NoError(t, err)
			_, err = asn1.Unmarshal(encoded, &encrypted)
			require.NoError(t, err)
			plain, err := cmp.DecryptForPOP(encrypted, private, version)
			require.NoError(t, err)
			require.Equal(t, []byte("issued certificate"), plain)
		})
	}
}

func TestPOPChallengeWideInteger(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	sender := asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 4, IsCompound: true, Bytes: []byte{0x30, 0}}
	value := new(big.Int).Lsh(big.NewInt(1), 511)
	der, err := asn1.Marshal(cmp.Rand{Integer: value, Sender: sender})
	require.NoError(t, err)
	encrypted, err := cmp.EncryptForPOP(der, &x509.Certificate{PublicKey: key.Public(), RawIssuer: []byte{0x30, 0}, SerialNumber: big.NewInt(0)}, cmp.VersionCMP2021)
	require.NoError(t, err)
	encrypted.Class, encrypted.Tag, encrypted.FullBytes = asn1.ClassUniversal, asn1.TagSequence, nil
	der, err = asn1.Marshal(encrypted)
	require.NoError(t, err)
	challenge := cmp.Challenge{
		OWF:           pkiutil.AlgorithmIdentifier{Algorithm: oids.OidASN1SHA256},
		Witness:       cmp.POPWitness(value),
		EncryptedRand: asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true, Bytes: der},
	}
	_, err = cmp.DecryptPOPChallenge(challenge, key, sender, cmp.VersionCMP2021)
	require.NoError(t, err, "RFC Rand INTEGER has no 256-bit limit")
}
