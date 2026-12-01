package cmp_test

import (
	"encoding/asn1"
	"encoding/hex"
	"testing"

	"github.com/otpki/otpki-pkg/cmp"
	"github.com/stretchr/testify/require"
)

func TestRevocationRequestUsesSequenceOfDetails(t *testing.T) {
	message := confirmation()
	message.Body = cmp.PKIBody{Type: cmp.BodyTypeRR, Value: cmp.RevReqContent{Details: []cmp.RevDetails{{CertDetails: asn1.RawValue{FullBytes: []byte{0x30, 0}}}}}}
	body, err := cmp.EncodeBodyRaw(message)
	require.NoError(t, err)
	// SEQUENCE OF RevDetails, each containing a CertTemplate; no extra wrapper.
	expected, err := hex.DecodeString("300430023000")
	require.NoError(t, err)
	require.Equal(t, expected, body.Bytes)
	wire, err := cmp.MarshalPKIMessage(message)
	require.NoError(t, err)
	decoded, _, _, err := cmp.DecodePKIMessage(wire)
	require.NoError(t, err)
	content, ok := decoded.Body.Value.(cmp.RevReqContent)
	require.True(t, ok)
	require.Len(t, content.Details, 1)
	require.Equal(t, []byte{0x30, 0}, content.Details[0].CertDetails.FullBytes)
}

func TestRevocationResponseDER(t *testing.T) {
	for _, tc := range []struct {
		name, der             string
		rejection, identifier bool
	}{
		{name: "accepted", der: "300730053003020100"},
		{name: "rejection without statusString", der: "300b3009300702010203020780", rejection: true},
		{name: "certificate identifier", der: "301430053003020100a00b30093007a4023000020107", identifier: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			der, err := hex.DecodeString(tc.der)
			require.NoError(t, err)
			// Place independent DER in the response body, instead of round-tripping
			// the same Go structure through both sides of the test.
			message := confirmation()
			message.Body = cmp.PKIBody{Type: cmp.BodyTypeRP, Value: cmp.RevRepContent{Status: []cmp.PKIStatusInfo{{Status: cmp.PKIStatusAccepted}}}}
			wire, err := cmp.MarshalPKIMessage(message)
			require.NoError(t, err)
			var fields []asn1.RawValue
			_, err = asn1.Unmarshal(wire, &fields)
			require.NoError(t, err)
			fields[1].FullBytes = nil
			fields[1].Bytes = der
			wire, err = asn1.Marshal(fields)
			require.NoError(t, err)
			decoded, _, _, err := cmp.DecodePKIMessage(wire)
			require.NoError(t, err)
			content, ok := decoded.Body.Value.(cmp.RevRepContent)
			require.True(t, ok)
			require.Len(t, content.Status, 1)
			if tc.rejection {
				require.Equal(t, cmp.PKIStatusRejection, content.Status[0].Status)
				require.Equal(t, 1, content.Status[0].FailInfo.At(0))
			}
			if tc.identifier {
				require.Len(t, content.RevCerts, 1)
				require.Equal(t, int64(7), content.RevCerts[0].SerialNumber.Int64())
			}
			encoded, err := cmp.EncodeBodyRaw(decoded)
			require.NoError(t, err)
			require.Equal(t, der, encoded.Bytes)
		})
	}
}
