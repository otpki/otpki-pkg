package cms

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mlkem"
	"crypto/rand"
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

func TestKEMEnvelopeOpenSSL(t *testing.T) {
	if os.Getenv("RUN_OPENSSL_TESTS") != "1" {
		t.Skip("manual OpenSSL test; set RUN_OPENSSL_TESTS=1 to run")
	}
	openssl, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("OpenSSL is unavailable")
	}
	algorithms, err := exec.CommandContext(t.Context(), openssl, "list", "-kem-algorithms").CombinedOutput()
	if err != nil || !bytes.Contains(algorithms, []byte("ML-KEM-768")) {
		t.Skip("OpenSSL lacks ML-KEM")
	}
	private, err := mlkem.GenerateKey768()
	require.NoError(t, err)
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "recipient"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageKeyEncipherment}
	der, err := x509.CreateCertificate(rand.Reader, template, template, private.EncapsulationKey(), signer)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	plain := []byte("CMP ML-KEM encrypted certificate")
	envelope, err := Encrypt(plain, oids.OidContentTypeData, cert, nil)
	require.NoError(t, err)
	encoded, err := asn1.Marshal(contentInfo{ContentType: oids.OidContentTypeEnvelopedData, Content: asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true, Bytes: envelope}})
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	require.NoError(t, err)
	dir := t.TempDir()
	input, keyPath, certPath := filepath.Join(dir, "envelope.der"), filepath.Join(dir, "key.pem"), filepath.Join(dir, "cert.pem")
	require.NoError(t, os.WriteFile(input, encoded, 0o600))
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600))
	require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	output, err := exec.CommandContext(t.Context(), openssl, "cms", "-decrypt", "-inform", "DER", "-in", input, "-recip", certPath, "-inkey", keyPath).CombinedOutput()
	require.NoError(t, err, "%s", output)
	require.Equal(t, plain, output)
}
