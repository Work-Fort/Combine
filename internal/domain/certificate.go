package domain

import (
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
)

// CertificateCaller returns the agent or service that a verified client
// certificate belongs to. When sanSuffix is non-empty, it finds a DNS SAN matching
// <single-label><normalized-suffix>. Otherwise it falls back to Subject.CN.
func CertificateCaller(leaf *x509.Certificate, sanSuffix string) (Caller, error) {
	var name string
	if sanSuffix != "" {
		suffix := "." + strings.TrimPrefix(sanSuffix, ".")
		for _, dns := range leaf.DNSNames {
			if strings.HasSuffix(dns, suffix) {
				label := strings.TrimSuffix(dns, suffix)
				if label != "" && !strings.Contains(label, ".") {
					name = label
					break
				}
			}
		}
		if name == "" {
			return Caller{}, fmt.Errorf("client certificate missing DNS SAN with suffix %q", suffix)
		}
	} else {
		name = strings.TrimSpace(leaf.Subject.CommonName)
		if name == "" {
			return Caller{}, errors.New("client certificate missing subject common name")
		}
	}

	return Caller{
		Subject:    name,
		Username:   name,
		Name:       name,
		AuthMethod: "mtls",
		Type:       IdentityTypeAgent,
		Principal:  Principal{Kind: PrincipalAgent, ID: name},
		NameTrust:  NameVouched,
	}, nil
}
