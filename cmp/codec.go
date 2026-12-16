package cmp

import (
	"encoding/asn1"
	"fmt"
	"slices"

	"github.com/otpki/iogo/crypto/x509"

	"github.com/otpki/otpki-pkg/crmf"
)

// Messages decodes nested envelopes and requires distinct, nonempty transaction
// IDs. Body errors remain available to the normal authenticated request handler.
func (content NestedMessageContent) Messages() ([]*PKIMessage, error) {
	if len(content) == 0 || len(content) > MaxNestedMessages {
		return nil, fmt.Errorf("nested requires 1 to %d messages", MaxNestedMessages)
	}
	messages := make([]*PKIMessage, 0, len(content))
	seen := make(map[string]bool, len(content))
	for _, raw := range content {
		message, _, _, err := DecodePKIMessage(raw)
		if message == nil {
			return nil, fmt.Errorf("invalid inner CMP envelope: %w", err)
		}
		id := string(message.Header.TransactionID)
		if id == "" || seen[id] {
			return nil, fmt.Errorf("missing or duplicate inner transaction ID")
		}
		seen[id] = true
		messages = append(messages, message)
	}
	return messages, nil
}

// DecodePKIMessage returns a partial message on body errors when the envelope
// is valid, so callers can authenticate the wire bytes before rejecting it.
func DecodePKIMessage(der []byte) (*PKIMessage, asn1.RawValue, asn1.RawValue, error) {
	var raw struct {
		Header     PKIHeader
		Body       asn1.RawValue
		Protection asn1.BitString  `asn1:"tag:0,optional,explicit"`
		ExtraCerts []asn1.RawValue `asn1:"tag:1,optional,explicit,sequence"`
	}

	var top asn1.RawValue
	if tail, err := asn1.Unmarshal(der, &top); err != nil || len(tail) != 0 || top.Class != asn1.ClassUniversal || top.Tag != asn1.TagSequence || !top.IsCompound {
		return nil, asn1.RawValue{}, asn1.RawValue{}, fmt.Errorf("CMP message must contain exactly one DER sequence")
	}
	rest := top.Bytes

	var hdrRV asn1.RawValue
	rest, err := asn1.Unmarshal(rest, &hdrRV)
	if err != nil {
		return nil, asn1.RawValue{}, asn1.RawValue{}, err
	}

	var bodyRV asn1.RawValue
	if rest, err = asn1.Unmarshal(rest, &bodyRV); err != nil {
		return nil, asn1.RawValue{}, asn1.RawValue{}, err
	}

	// Only the optional protection and extraCerts fields may follow the body.
	previousTag := -1
	for len(rest) > 0 {
		var field asn1.RawValue
		rest, err = asn1.Unmarshal(rest, &field)
		if err != nil || field.Class != asn1.ClassContextSpecific || !field.IsCompound || field.Tag < 0 || field.Tag > 1 || field.Tag <= previousTag {
			return nil, asn1.RawValue{}, asn1.RawValue{}, fmt.Errorf("invalid CMP envelope fields")
		}
		var value asn1.RawValue
		if tail, err := asn1.Unmarshal(field.Bytes, &value); err != nil || len(tail) != 0 {
			return nil, asn1.RawValue{}, asn1.RawValue{}, fmt.Errorf("invalid CMP optional field encoding")
		}
		previousTag = field.Tag
	}

	if _, err := asn1.Unmarshal(der, &raw); err != nil {
		return nil, asn1.RawValue{}, asn1.RawValue{}, err
	}

	body, bodyErr := decodePKIBody(raw.Body)
	body.Type = PKIBodyType(raw.Body.Tag)
	body.Raw = raw.Body

	cmpCerts := make([]CMPCertificate, 0, len(raw.ExtraCerts))
	for _, rv := range raw.ExtraCerts {
		c := CMPCertificate{Raw: rv.FullBytes}
		if cert, err := x509.ParseCertificate(rv.FullBytes); err == nil {
			c.Certificate = cert
		}
		cmpCerts = append(cmpCerts, c)
	}

	msg := &PKIMessage{
		Header:         raw.Header,
		Body:           body,
		ExtraCerts:     cmpCerts,
		WireMessageDER: slices.Clone(der),
		WireHeaderDER:  hdrRV.FullBytes,
		WireBodyDER:    bodyRV.FullBytes,
	}

	if len(raw.Protection.Bytes) != 0 || raw.Protection.BitLength != 0 {
		msg.Protection = &raw.Protection
	}

	return msg, hdrRV, bodyRV, bodyErr
}

func decodePKIBody(raw asn1.RawValue) (PKIBody, error) {
	if raw.Class != asn1.ClassContextSpecific || !raw.IsCompound {
		return PKIBody{}, fmt.Errorf("bad ASN.1 class for PKIBody: %d", raw.Class)
	}

	var inner asn1.RawValue
	tail, err := asn1.Unmarshal(raw.Bytes, &inner)
	if err != nil || len(tail) != 0 {
		return PKIBody{}, fmt.Errorf("invalid PKIBody encoding")
	}
	bodyType := PKIBodyType(raw.Tag)
	if bodyType != BodyTypePKIConf && (inner.Class != asn1.ClassUniversal || inner.Tag != asn1.TagSequence || !inner.IsCompound) {
		return PKIBody{}, fmt.Errorf("PKIBody requires an explicit sequence")
	}
	body := PKIBody{Type: bodyType}

	switch bodyType {
	case BodyTypeNested:
		var content NestedMessageContent
		for rest := inner.Bytes; len(rest) > 0; {
			if len(content) == MaxNestedMessages {
				return PKIBody{}, fmt.Errorf("too many nested messages")
			}
			var message asn1.RawValue
			rest, err = asn1.Unmarshal(rest, &message)
			if err != nil || message.Class != asn1.ClassUniversal || message.Tag != asn1.TagSequence || !message.IsCompound {
				return PKIBody{}, fmt.Errorf("nested content must contain PKIMessage sequences")
			}
			content = append(content, slices.Clone(message.FullBytes))
		}
		if len(content) == 0 {
			return PKIBody{}, fmt.Errorf("empty nested message sequence")
		}
		body.Value = content
	case BodyTypeIR, BodyTypeCR, BodyTypeKUR:
		inner := raw.Bytes
		crm, err := crmf.UnmarshalCertReqMessagesWithRaw(inner)
		if err != nil {
			return PKIBody{}, fmt.Errorf("decoding %s CertReqMessages: %w", bodyType, err)
		}
		body.Value = crm
	case BodyTypeIP, BodyTypeCP, BodyTypeKUP:
		inner := raw.Bytes
		var rep CertRepMessage
		if _, err := asn1.Unmarshal(inner, &rep); err != nil {
			return PKIBody{}, fmt.Errorf("decoding %s CertRepMessage: %w", bodyType, err)
		}
		body.Value = rep
	case BodyTypePOPDecChall:
		var content POPDecKeyChallContent
		if rest, err := asn1.Unmarshal(raw.Bytes, &content); err != nil || len(rest) != 0 {
			return PKIBody{}, fmt.Errorf("invalid decryption POP challenges")
		}
		body.Value = content
	case BodyTypePOPDecResp:
		var content POPDecKeyRespContent
		if rest, err := asn1.Unmarshal(raw.Bytes, &content); err != nil || len(rest) != 0 {
			return PKIBody{}, fmt.Errorf("invalid decryption POP responses")
		}
		body.Value = content
	case BodyTypeP10CR:
		body.Value = raw.Bytes
	case BodyTypeRR:
		var details []RevDetails
		inner := raw.Bytes
		if rest, err := asn1.Unmarshal(inner, &details); err != nil || len(rest) != 0 {
			return PKIBody{}, fmt.Errorf("invalid rr RevReqContent")
		}
		body.Value = RevReqContent{Details: details}
	case BodyTypeRP:
		rp, err := decodeRevRepContent(raw.Bytes)
		if err != nil {
			return PKIBody{}, err
		}
		body.Value = rp
	case BodyTypeCertConf:
		inner := raw.Bytes
		cc, err := decodeCertConfirmContent(inner)
		if err != nil {
			return PKIBody{}, fmt.Errorf("decoding certConf CertConfirmContent: %w", err)
		}
		body.Value = cc
	case BodyTypePollReq:
		var prc PollReqContent
		inner := raw.Bytes
		if _, err := asn1.Unmarshal(inner, &prc); err != nil {
			return PKIBody{}, fmt.Errorf("decoding pollReq PollReqContent: %w", err)
		}
		body.Value = prc
	case BodyTypePollRep:
		var prc PollRepContent
		inner := raw.Bytes
		if _, err := asn1.Unmarshal(inner, &prc); err != nil {
			return PKIBody{}, fmt.Errorf("decoding pollRep PollRepContent: %w", err)
		}
		body.Value = prc
	case BodyTypePKIConf:
		if string(raw.Bytes) != string(asn1.NullBytes) {
			return PKIBody{}, fmt.Errorf("invalid pkiConf")
		}
		body.Value = asn1.NullRawValue
	case BodyTypeGenM, BodyTypeGenP:
		var values GenMsgContent
		tail, err := asn1.Unmarshal(raw.Bytes, &values)
		if err != nil || len(tail) != 0 {
			return PKIBody{}, fmt.Errorf("invalid general message")
		}
		body.Value = values
	case BodyTypeError:
		emc, err := decodeErrorMsgContent(raw.Bytes)
		if err != nil {
			return PKIBody{}, fmt.Errorf("decoding error ErrorMsgContent: %w", err)
		}
		body.Value = emc
	default:
		return PKIBody{}, fmt.Errorf("unsupported PKIBody tag: %d", raw.Tag)
	}

	return body, nil
}

func EncodeBodyRaw(msg *PKIMessage) (asn1.RawValue, error) {
	if msg == nil {
		return asn1.RawValue{}, fmt.Errorf("encoding PKIBody requires a message")
	}

	switch msg.Body.Type {
	case BodyTypeNested:
		content, ok := msg.Body.Value.(NestedMessageContent)
		if !ok || len(content) == 0 || len(content) > MaxNestedMessages {
			return asn1.RawValue{}, fmt.Errorf("nested: expected 1 to %d PKIMessages", MaxNestedMessages)
		}
		messages := make([]asn1.RawValue, len(content))
		for i, encoded := range content {
			if rest, err := asn1.Unmarshal(encoded, &messages[i]); err != nil || len(rest) != 0 || messages[i].Class != asn1.ClassUniversal || messages[i].Tag != asn1.TagSequence || !messages[i].IsCompound {
				return asn1.RawValue{}, fmt.Errorf("nested: invalid PKIMessage at index %d", i)
			}
		}
		der, err := asn1.Marshal(messages)
		if err != nil {
			return asn1.RawValue{}, err
		}
		return asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: int(BodyTypeNested), IsCompound: true, Bytes: der}, nil
	case BodyTypeIR, BodyTypeCR, BodyTypeKUR:
		crm, ok := msg.Body.Value.(crmf.CertReqMessages)
		if !ok {
			return asn1.RawValue{}, fmt.Errorf("%s: expected CertReqMessages, got %T", msg.Body.Type, msg.Body.Value)
		}
		inner, err := crmf.MarshalCertReqMessages(crm)
		if err != nil {
			return asn1.RawValue{}, fmt.Errorf("marshaling %s CertReqMessages: %w", msg.Body.Type, err)
		}
		return asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        int(msg.Body.Type),
			IsCompound: true,
			Bytes:      inner,
		}, nil
	case BodyTypePOPDecChall, BodyTypePOPDecResp:
		switch msg.Body.Value.(type) {
		case POPDecKeyChallContent:
			if msg.Body.Type != BodyTypePOPDecChall {
				return asn1.RawValue{}, fmt.Errorf("invalid POP response content")
			}
		case POPDecKeyRespContent:
			if msg.Body.Type != BodyTypePOPDecResp {
				return asn1.RawValue{}, fmt.Errorf("invalid POP challenge content")
			}
		default:
			return asn1.RawValue{}, fmt.Errorf("invalid decryption POP content")
		}
		inner, err := asn1.Marshal(msg.Body.Value)
		if err != nil {
			return asn1.RawValue{}, err
		}
		return asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: int(msg.Body.Type), IsCompound: true, Bytes: inner}, nil
	case BodyTypeP10CR:
		der, ok := msg.Body.Value.([]byte)
		if !ok {
			return asn1.RawValue{}, fmt.Errorf("p10cr: expected []byte, got %T", msg.Body.Value)
		}
		return asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        int(msg.Body.Type),
			IsCompound: true,
			Bytes:      der,
		}, nil
	case BodyTypeRR:
		rr, ok := msg.Body.Value.(RevReqContent)
		if !ok {
			return asn1.RawValue{}, fmt.Errorf("rr: expected RevReqContent, got %T", msg.Body.Value)
		}
		inner, err := asn1.Marshal(rr.Details)
		if err != nil {
			return asn1.RawValue{}, fmt.Errorf("marshaling rr RevReqContent: %w", err)
		}
		return asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        int(msg.Body.Type),
			IsCompound: true,
			Bytes:      inner,
		}, nil
	case BodyTypeCertConf:
		cc, ok := msg.Body.Value.(CertConfirmContent)
		if !ok {
			return asn1.RawValue{}, fmt.Errorf("certConf: expected CertConfirmContent, got %T", msg.Body.Value)
		}
		inner, err := asn1.Marshal(cc)
		if err != nil {
			return asn1.RawValue{}, fmt.Errorf("marshaling certConf CertConfirmContent: %w", err)
		}
		return asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        int(msg.Body.Type),
			IsCompound: true,
			Bytes:      inner,
		}, nil
	case BodyTypePollReq:
		prc, ok := msg.Body.Value.(PollReqContent)
		if !ok {
			return asn1.RawValue{}, fmt.Errorf("pollReq: expected PollReqContent, got %T", msg.Body.Value)
		}
		inner, err := asn1.Marshal(prc)
		if err != nil {
			return asn1.RawValue{}, fmt.Errorf("marshaling pollReq PollReqContent: %w", err)
		}
		return asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        int(msg.Body.Type),
			IsCompound: true,
			Bytes:      inner,
		}, nil
	case BodyTypePollRep:
		prc, ok := msg.Body.Value.(PollRepContent)
		if !ok {
			return asn1.RawValue{}, fmt.Errorf("pollRep: expected PollRepContent, got %T", msg.Body.Value)
		}
		inner, err := asn1.Marshal(prc)
		if err != nil {
			return asn1.RawValue{}, fmt.Errorf("marshaling pollRep PollRepContent: %w", err)
		}
		return asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        int(msg.Body.Type),
			IsCompound: true,
			Bytes:      inner,
		}, nil
	case BodyTypeIP, BodyTypeCP, BodyTypeKUP:
		crm, ok := msg.Body.Value.(CertRepMessage)
		if !ok {
			return asn1.RawValue{}, fmt.Errorf("%s: expected CertRepMessage, got %T", msg.Body.Type, msg.Body.Value)
		}
		inner, err := asn1.Marshal(crm)
		if err != nil {
			return asn1.RawValue{}, fmt.Errorf("marshaling %s CertRepMessage: %w", msg.Body.Type, err)
		}
		return asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        int(msg.Body.Type),
			IsCompound: true,
			Bytes:      inner,
		}, nil
	case BodyTypeRP:
		rp, ok := msg.Body.Value.(RevRepContent)
		if !ok {
			return asn1.RawValue{}, fmt.Errorf("rp: expected RevRepContent, got %T", msg.Body.Value)
		}
		inner, err := asn1.Marshal(rp)
		if err != nil {
			return asn1.RawValue{}, fmt.Errorf("marshaling rp RevRepContent: %w", err)
		}
		return asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        int(msg.Body.Type),
			IsCompound: true,
			Bytes:      inner,
		}, nil
	case BodyTypePKIConf:
		return asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        int(msg.Body.Type),
			IsCompound: true,
			Bytes:      asn1.NullBytes,
		}, nil
	case BodyTypeGenM, BodyTypeGenP:
		values, ok := msg.Body.Value.(GenMsgContent)
		if !ok {
			return asn1.RawValue{}, fmt.Errorf("expected general message")
		}
		der, err := asn1.Marshal(values)
		if err != nil {
			return asn1.RawValue{}, err
		}
		return asn1.RawValue{Class: 2, Tag: int(msg.Body.Type), IsCompound: true, Bytes: der}, nil
	case BodyTypeError:
		emc, ok := msg.Body.Value.(ErrorMsgContent)
		if !ok {
			return asn1.RawValue{}, fmt.Errorf("error: expected ErrorMsgContent, got %T", msg.Body.Value)
		}
		inner, err := asn1.Marshal(emc)
		if err != nil {
			return asn1.RawValue{}, fmt.Errorf("marshaling error ErrorMsgContent: %w", err)
		}
		return asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        int(msg.Body.Type),
			IsCompound: true,
			Bytes:      inner,
		}, nil
	default:
		return asn1.RawValue{}, fmt.Errorf("encoding PKIBody does not support body type %s", msg.Body.Type)
	}
}

func MarshalPKIFreeText(ft PKIFreeText) (asn1.RawValue, error) {
	items := make([]asn1.RawValue, 0, len(ft))

	for _, s := range ft {
		der, err := asn1.MarshalWithParams(string(s), "utf8")
		if err != nil {
			return asn1.RawValue{}, err
		}

		var rv asn1.RawValue
		if _, err := asn1.Unmarshal(der, &rv); err != nil {
			return asn1.RawValue{}, err
		}
		items = append(items, rv)
	}

	seqDER, err := asn1.Marshal(items)
	if err != nil {
		return asn1.RawValue{}, err
	}

	var seqRV asn1.RawValue
	if _, err := asn1.Unmarshal(seqDER, &seqRV); err != nil {
		return asn1.RawValue{}, err
	}
	return seqRV, nil
}

// Decode status by tag: an optional RawValue statusString otherwise consumes
// failInfo when no explanatory text is present.
func decodeErrorMsgContent(der []byte) (ErrorMsgContent, error) {
	var content ErrorMsgContent
	var sequence, status asn1.RawValue
	if _, err := asn1.Unmarshal(der, &sequence); err != nil {
		return content, err
	}
	rest, err := asn1.Unmarshal(sequence.Bytes, &status)
	if err != nil {
		return content, err
	}
	content.Status, err = decodePKIStatusInfo(status)
	if err != nil {
		return content, err
	}
	if len(rest) > 0 && rest[0] == asn1.TagInteger {
		rest, err = asn1.Unmarshal(rest, &content.ErrorCode)
		if err != nil {
			return content, err
		}
	}
	if len(rest) > 0 {
		rest, err = asn1.Unmarshal(rest, &content.ErrorDetail)
		if err != nil || content.ErrorDetail.Class != asn1.ClassUniversal || content.ErrorDetail.Tag != asn1.TagSequence || !content.ErrorDetail.IsCompound {
			return content, fmt.Errorf("invalid CMP error details")
		}
	}
	if len(rest) != 0 {
		return content, fmt.Errorf("unexpected CMP error fields")
	}
	return content, nil
}
