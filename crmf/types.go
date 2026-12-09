package crmf

import (
	"crypto/x509/pkix"
	"encoding/asn1"
	"math/big"

	"github.com/otpki/otpki-pkg/pkiutil"
)

// AttributeTypeAndValue ::= SEQUENCE { type OBJECT IDENTIFIER, value ANY DEFINED BY type }
type AttributeTypeAndValue struct {
	Type  asn1.ObjectIdentifier
	Value asn1.RawValue
}

// CertTemplate ::= SEQUENCE { ... }
// Only the fields you need for now.
type CertTemplate struct {
	Version      int                          `asn1:"optional,tag:0"`
	SerialNumber *big.Int                     `asn1:"optional,tag:1"`
	Issuer       asn1.RawValue                `asn1:"optional,tag:3"`
	Subject      asn1.RawValue                `asn1:"optional,tag:5"` // pkix.Name-encoded DER (Name)
	PublicKey    pkiutil.SubjectPublicKeyInfo `asn1:"optional,tag:6"`
	Extensions   []pkix.Extension             `asn1:"optional,tag:9,sequence"`
}

// CertRequest ::= SEQUENCE { certReqId INTEGER, certTemplate CertTemplate, controls OPTIONAL }
type CertRequest struct {
	CertReqID    int
	CertTemplate CertTemplate
	// Controls omitted for now
}

type CertReqMsg struct {
	CertReq CertRequest
	Popo    asn1.RawValue `asn1:"optional"`
	// RegInfo not needed yet
	// RegInfo []AttributeTypeAndValue `asn1:"optional,sequence"`

	// Not part of ASN.1; set by decoder so POP verification uses exact bytes.
	RawCertReqDER []byte `asn1:"-"`
}

// for decoding only
type certReqMsgWire struct {
	CertReq asn1.RawValue
	Popo    asn1.RawValue `asn1:"optional"` // raw CHOICE wrapper stays here
	RegInfo asn1.RawValue `asn1:"optional"`
}

func UnmarshalCertReqMessagesWithRaw(der []byte) (CertReqMessages, error) {
	// Outer is SEQUENCE OF CertReqMsg; easiest decode is into []RawValue.
	var elems []asn1.RawValue
	if _, err := asn1.Unmarshal(der, &elems); err != nil {
		return nil, err
	}
	out := make(CertReqMessages, 0, len(elems))
	for _, e := range elems {
		var w certReqMsgWire
		if _, err := asn1.Unmarshal(e.FullBytes, &w); err != nil {
			return nil, err
		}

		var cr CertRequest
		if _, err := asn1.Unmarshal(w.CertReq.FullBytes, &cr); err != nil {
			return nil, err
		}

		rm := CertReqMsg{
			CertReq:       cr,
			Popo:          w.Popo,
			RawCertReqDER: append([]byte(nil), w.CertReq.FullBytes...),
		}
		out = append(out, rm)
	}
	return out, nil
}

// CertReqMessages ::= SEQUENCE SIZE (1..MAX) OF CertReqMsg
type CertReqMessages []CertReqMsg

func MarshalCertReqMsgDER(m CertReqMsg) ([]byte, error) {
	requestDER := m.RawCertReqDER
	if len(requestDER) == 0 {
		var err error
		requestDER, err = asn1.Marshal(m.CertReq)
		if err != nil {
			return nil, err
		}
	}
	return asn1.Marshal(certReqMsgWire{CertReq: asn1.RawValue{FullBytes: requestDER}, Popo: m.Popo})
}

func UnmarshalCertReqMsgDER(der []byte) (CertReqMsg, error) {
	var m CertReqMsg
	_, err := asn1.Unmarshal(der, &m)
	return m, err
}

// MarshalCertReqMessages omits parser metadata and preserves the original
// CertRequest bytes when available, since signature POP covers those bytes.
func MarshalCertReqMessages(messages CertReqMessages) ([]byte, error) {
	encoded := make([]asn1.RawValue, 0, len(messages))
	for _, message := range messages {
		der, err := MarshalCertReqMsgDER(message)
		if err != nil {
			return nil, err
		}
		encoded = append(encoded, asn1.RawValue{FullBytes: der})
	}
	return asn1.Marshal(encoded)
}
