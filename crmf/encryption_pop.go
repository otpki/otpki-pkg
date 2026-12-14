package crmf

import (
	"encoding/asn1"
	"fmt"
)

// SubsequentMessage selects how possession of a decryption key is demonstrated.
type SubsequentMessage int

const (
	EncryptedCertificate SubsequentMessage = iota
	ChallengeResponse
)

const POPKeyEncipherment = 2

func BuildSubsequentPOP(method SubsequentMessage) (asn1.RawValue, error) {
	if method != EncryptedCertificate && method != ChallengeResponse {
		return asn1.RawValue{}, fmt.Errorf("unsupported subsequent POP method")
	}
	inner, err := asn1.MarshalWithParams(int(method), "tag:1")
	if err != nil {
		return asn1.RawValue{}, err
	}
	return asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: POPKeyEncipherment, IsCompound: true, Bytes: inner}, nil
}

// SubsequentPOP recognizes keyEncipherment with a subsequentMessage choice.
// Other POP choices remain the responsibility of the submitting protocol.
func SubsequentPOP(pop asn1.RawValue) (SubsequentMessage, bool, error) {
	if pop.Class != asn1.ClassContextSpecific || pop.Tag != POPKeyEncipherment {
		return 0, false, nil
	}
	if !pop.IsCompound {
		return 0, true, fmt.Errorf("invalid keyEncipherment POP")
	}
	var method int
	rest, err := asn1.UnmarshalWithParams(pop.Bytes, &method, "tag:1")
	if err != nil || len(rest) != 0 || (method != int(EncryptedCertificate) && method != int(ChallengeResponse)) {
		return 0, true, fmt.Errorf("unsupported keyEncipherment POP choice")
	}
	return SubsequentMessage(method), true, nil
}
