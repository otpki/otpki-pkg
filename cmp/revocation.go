package cmp

import (
	"encoding/asn1"
	"fmt"

	"github.com/otpki/otpki-pkg/pkiutil"
)

func decodeRevRepContent(der []byte) (RevRepContent, error) {
	// Decode statusInfo optional fields by tag: an optional RawValue would
	// otherwise consume failInfo when statusString is absent.
	var wire struct {
		Status   []asn1.RawValue `asn1:"sequence"`
		RevCerts []CertID        `asn1:"optional,tag:0,explicit,sequence"`
		CRLs     []asn1.RawValue `asn1:"optional,tag:1,explicit,sequence"`
	}
	rest, err := asn1.Unmarshal(der, &wire)
	if err != nil || len(rest) != 0 || len(wire.Status) == 0 {
		return RevRepContent{}, fmt.Errorf("invalid rp RevRepContent")
	}
	result := RevRepContent{RevCerts: wire.RevCerts, CRLs: wire.CRLs}
	for _, raw := range wire.Status {
		if raw.Class != asn1.ClassUniversal || raw.Tag != asn1.TagSequence || !raw.IsCompound {
			return RevRepContent{}, fmt.Errorf("invalid revocation statusInfo")
		}
		var status PKIStatusInfo
		remaining, err := asn1.Unmarshal(raw.Bytes, &status.Status)
		if err != nil {
			return RevRepContent{}, err
		}
		if len(remaining) > 0 && remaining[0] == pkiutil.DerSequence {
			remaining, err = asn1.Unmarshal(remaining, &status.StatusString)
			if err != nil {
				return RevRepContent{}, err
			}
		}
		if len(remaining) > 0 {
			remaining, err = asn1.Unmarshal(remaining, &status.FailInfo)
			if err != nil {
				return RevRepContent{}, err
			}
		}
		if len(remaining) != 0 {
			return RevRepContent{}, fmt.Errorf("unexpected revocation statusInfo fields")
		}
		result.Status = append(result.Status, status)
	}
	return result, nil
}
