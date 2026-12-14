package cms

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/otpki/iogo/crypto/x509"
	"github.com/otpki/otpki-pkg/oids"
	"github.com/stretchr/testify/require"
)

func TestGeneratedKeyDelivery(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "KGA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment}
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &rsaKey.PublicKey, rsaKey)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(certDER)
	require.NoError(t, err)
	generated, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template.SerialNumber = big.NewInt(2)
	issuedDER, err := x509.CreateCertificate(rand.Reader, template, cert, &generated.PublicKey, rsaKey)
	require.NoError(t, err)
	issued, err := x509.ParseCertificate(issuedDER)
	require.NoError(t, err)
	signed, err := SignKeyPackage(generated, cert, rsaKey, nil)
	require.NoError(t, err)
	recovered, err := VerifyKeyPackage(signed, cert, issued)
	require.NoError(t, err)
	require.True(t, generated.Equal(recovered))
	_, err = VerifyKeyPackage(signed, issued, issued)
	require.ErrorContains(t, err, "signer")
	_, err = VerifyKeyPackage(signed, cert, cert)
	require.ErrorContains(t, err, "mismatch")
	for _, password := range []bool{false, true} {
		t.Run(map[bool]string{false: "RSA OAEP", true: "password"}[password], func(t *testing.T) {
			recipient := cert
			var secret []byte
			if password {
				recipient = nil
				secret = []byte("shared credential")
			}
			der, err := Encrypt(signed, oids.OidContentTypeSignedData, recipient, secret)
			require.NoError(t, err)
			var plain []byte
			var contentType asn1.ObjectIdentifier
			if password {
				plain, contentType, err = Decrypt(der, nil, nil, secret)
			} else {
				plain, contentType, err = Decrypt(der, cert, rsaKey, nil)
			}
			require.NoError(t, err)
			require.True(t, contentType.Equal(oids.OidContentTypeSignedData))
			require.Equal(t, signed, plain)
			if password {
				_, _, err = Decrypt(der, nil, nil, []byte("wrong"))
				require.Error(t, err)
			}
			t.Run("OpenSSL", func(t *testing.T) {
				if os.Getenv("RUN_OPENSSL_TESTS") != "1" {
					t.Skip("manual OpenSSL test; set RUN_OPENSSL_TESTS=1 to run")
				}
				// Cross-check the emitted recipient and content encryption with OpenSSL.
				openssl, err := exec.LookPath("openssl")
				if err != nil {
					t.Skip("OpenSSL is unavailable")
				}
				dir := t.TempDir()
				envelope := mustMarshal(contentInfo{ContentType: oids.OidContentTypeEnvelopedData, Content: asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true, Bytes: der}})
				input := filepath.Join(dir, "envelope.der")
				require.NoError(t, os.WriteFile(input, envelope, 0o600))
				args := []string{"cms", "-decrypt", "-inform", "DER", "-in", input}
				if password {
					args = append(args, "-pwri_password", string(secret))
				} else {
					certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
					require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o600))
					require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)}), 0o600))
					args = append(args, "-recip", certPath, "-inkey", keyPath)
				}
				var stderr bytes.Buffer
				cmd := exec.CommandContext(t.Context(), openssl, args...)
				cmd.Stderr = &stderr
				decrypted, err := cmd.Output()
				require.NoError(t, err, stderr.String())
				require.Equal(t, signed, decrypted)
			})
		})
	}
}
