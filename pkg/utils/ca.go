package utils

import (
	"crypto/x509"
	"fmt"
)

// LoadSystemCAPool loads the host's public CA trust store. CloudPing does not
// accept private CA files, URLs, or additional per-connection trust roots.
func LoadSystemCAPool() (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("load system CA store: %w", err)
	}
	return pool, nil
}
