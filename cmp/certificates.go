package cmp

// AppendCertificates appends certificates without duplicates, preserving first-seen order.
// It does not validate certificates or establish trust.
func AppendCertificates(certificates []CMPCertificate, additional ...CMPCertificate) []CMPCertificate {
	out := make([]CMPCertificate, 0, len(certificates)+len(additional))
	seen := make(map[string]bool, cap(out))
	for _, group := range [][]CMPCertificate{certificates, additional} {
		for _, cert := range group {
			der := cert.Raw
			if len(der) == 0 && cert.Certificate != nil {
				der = cert.Certificate.Raw
			}
			if len(der) == 0 || seen[string(der)] {
				continue
			}
			seen[string(der)] = true
			out = append(out, cert)
		}
	}
	return out
}
