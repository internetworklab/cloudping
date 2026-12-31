package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"os"
	"sync/atomic"
	"time"
)

const defaultCertificateReloadInterval = 30 * time.Second

type certificateFileMetadata struct {
	modTime time.Time
	size    int64
}
type certificatePairMetadata struct{ cert, key certificateFileMetadata }

func (metadata certificatePairMetadata) equal(other certificatePairMetadata) bool {
	return metadata.cert == other.cert && metadata.key == other.key
}

type servingCertificateSnapshot struct {
	certificate *tls.Certificate
	metadata    certificatePairMetadata
}

// certificateReloader publishes complete validated pairs without locks or disk I/O
// on the handshake path. Cloned TLS configs retain the same dynamic callback.
type certificateReloader struct {
	certFile string
	keyFile  string
	interval time.Duration
	current  atomic.Pointer[servingCertificateSnapshot]
}

func newCertificateReloader(certFile, keyFile string) (*certificateReloader, error) {
	reloader := &certificateReloader{certFile: certFile, keyFile: keyFile, interval: defaultCertificateReloadInterval}
	if _, err := reloader.reload(); err != nil {
		return nil, err
	}
	return reloader, nil
}

func (reloader *certificateReloader) getCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	snapshot := reloader.current.Load()
	if snapshot == nil {
		return nil, errors.New("TLS serving certificate is not loaded")
	}
	return snapshot.certificate, nil
}

func statCertificatePair(certFile, keyFile string) (certificatePairMetadata, error) {
	certInfo, err := os.Stat(certFile)
	if err != nil {
		return certificatePairMetadata{}, err
	}
	keyInfo, err := os.Stat(keyFile)
	if err != nil {
		return certificatePairMetadata{}, err
	}
	return certificatePairMetadata{
		cert: certificateFileMetadata{modTime: certInfo.ModTime(), size: certInfo.Size()},
		key:  certificateFileMetadata{modTime: keyInfo.ModTime(), size: keyInfo.Size()},
	}, nil
}

// reload captures metadata before reading. A replacement during the read is retried
// on the next poll instead of being incorrectly recorded as already loaded.
func (reloader *certificateReloader) reload() (bool, error) {
	metadata, err := statCertificatePair(reloader.certFile, reloader.keyFile)
	if err != nil {
		return false, err
	}
	previous := reloader.current.Load()
	if previous != nil && previous.metadata.equal(metadata) {
		return false, nil
	}
	certificate, err := tls.LoadX509KeyPair(reloader.certFile, reloader.keyFile)
	if err != nil {
		return false, err
	}
	reloader.current.Store(&servingCertificateSnapshot{certificate: &certificate, metadata: metadata})
	return true, nil
}

func (reloader *certificateReloader) run(ctx context.Context) {
	interval := reloader.interval
	if interval <= 0 {
		interval = defaultCertificateReloadInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var lastError string
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			changed, err := reloader.reload()
			if err != nil {
				if message := err.Error(); message != lastError {
					log.Printf("TLS certificate reload failed; retaining previous certificate: %v", err)
					lastError = message
				}
				continue
			}
			if lastError != "" {
				log.Printf("TLS certificate reload recovered")
				lastError = ""
			}
			if changed {
				log.Printf("TLS certificate reloaded from %s", reloader.certFile)
			}
		}
	}
}
