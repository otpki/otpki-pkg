package cmp_test

import (
	"bytes"
	"encoding/asn1"
	"testing"

	"github.com/otpki/otpki-pkg/cmp"
)

func TestNestedPreservesInnerWire(t *testing.T) {
	message := confirmation()
	message.Header.TransactionID = []byte("nested-transaction")
	inner, err := cmp.MarshalPKIMessage(message)
	if err != nil {
		t.Fatal(err)
	}
	outer := confirmation()
	outer.Body = cmp.PKIBody{Type: cmp.BodyTypeNested, Value: cmp.NestedMessageContent{inner}}
	raw, err := cmp.MarshalPKIMessage(outer)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _, _, err := cmp.DecodePKIMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	content, ok := parsed.Body.Value.(cmp.NestedMessageContent)
	if !ok || len(content) != 1 || !bytes.Equal(content[0], inner) {
		t.Fatalf("inner wire changed: %x", content)
	}
	messages, err := content.Messages()
	if err != nil || len(messages) != 1 || !bytes.Equal(messages[0].WireMessageDER, inner) {
		t.Fatalf("decoding inner envelopes: %v", err)
	}
	for _, invalid := range []cmp.NestedMessageContent{nil, {asn1.NullBytes}, {append(bytes.Clone(inner), asn1.NullBytes...)}, make(cmp.NestedMessageContent, cmp.MaxNestedMessages+1)} {
		outer.Body.Value = invalid
		if _, err := cmp.MarshalPKIMessage(outer); err == nil {
			t.Fatal("accepted invalid nested sequence")
		}
	}
	// Decode rejects an empty sequence even when supplied by another encoder.
	empty, err := asn1.Marshal([]asn1.RawValue{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err = asn1.Marshal(struct {
		Header cmp.PKIHeader
		Body   asn1.RawValue
	}{outer.Header, asn1.RawValue{
		Class: asn1.ClassContextSpecific, Tag: int(cmp.BodyTypeNested), IsCompound: true, Bytes: empty,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := cmp.DecodePKIMessage(raw); err == nil {
		t.Fatal("decoded empty nested sequence")
	}
	missingID, err := cmp.MarshalPKIMessage(confirmation())
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []cmp.NestedMessageContent{nil, {asn1.NullBytes}, {missingID}, {inner, inner}, make(cmp.NestedMessageContent, cmp.MaxNestedMessages+1)} {
		if _, err := invalid.Messages(); err == nil {
			t.Fatal("accepted invalid inner envelopes or transaction IDs")
		}
	}
	malformedBody, err := asn1.Marshal(struct {
		Header cmp.PKIHeader
		Body   asn1.RawValue
	}{message.Header, asn1.RawValue{
		Class: asn1.ClassContextSpecific, Tag: int(cmp.BodyTypeIR), IsCompound: true, Bytes: asn1.NullBytes,
	}})
	if err != nil {
		t.Fatal(err)
	}
	messages, err = (cmp.NestedMessageContent{malformedBody}).Messages()
	if err != nil || len(messages) != 1 || messages[0].Body.Value != nil {
		t.Fatalf("malformed body must remain available for authenticated rejection: %v", err)
	}
}
