package crmf

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"testing"

	"github.com/otpki/iogo/crypto/x509"
	"github.com/stretchr/testify/require"
)

func TestEncryptedPrivateKey(t *testing.T) {
	recipient, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	generated, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	public, err := x509.MarshalPKIXPublicKey(generated.Public())
	require.NoError(t, err)
	cert := &x509.Certificate{PublicKey: recipient.Public(), KeyUsage: x509.KeyUsageKeyEncipherment}
	issued := &x509.Certificate{RawSubjectPublicKeyInfo: public}
	der, err := EncryptPrivateKey(generated, cert)
	require.NoError(t, err)
	recovered, err := DecryptPrivateKey(der, recipient, issued)
	require.NoError(t, err)
	require.True(t, generated.Equal(recovered))
	_, err = DecryptPrivateKey(der, recipient, cert)
	require.ErrorContains(t, err, "does not match")
	_, err = DecryptPrivateKey(append(der, 0), recipient, issued)
	require.Error(t, err)
	wrong, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	_, err = DecryptPrivateKey(der, wrong, issued)
	require.Error(t, err)
	cert.KeyUsage = x509.KeyUsageDigitalSignature
	_, err = EncryptPrivateKey(generated, cert)
	require.ErrorContains(t, err, "key-encipherment")
}
