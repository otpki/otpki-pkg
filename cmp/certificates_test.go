package cmp_test

import (
	"testing"

	"github.com/otpki/iogo/crypto/x509"
	"github.com/otpki/otpki-pkg/cmp"
	"github.com/stretchr/testify/require"
)

func TestAppendCertificates(t *testing.T) {
	first := cmp.CMPCertificate{Raw: []byte("signer")}
	issuer := cmp.CMPCertificate{Certificate: &x509.Certificate{Raw: []byte("issuer")}}
	extra := cmp.CMPCertificate{Raw: []byte("additional")}
	result := cmp.AppendCertificates([]cmp.CMPCertificate{first, issuer}, first, cmp.CMPCertificate{Raw: issuer.Certificate.Raw}, extra, cmp.CMPCertificate{})
	require.Equal(t, []cmp.CMPCertificate{first, issuer, extra}, result)
}
