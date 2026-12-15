package broker

import (
	"crypto/tls"
	"fmt"
	"log/slog"
	"sync"
)

// certReloader serves the server.tls certificate and picks up a renewed one when the files
// change, so a short-lived certificate does not need a broker restart.
type certReloader struct {
	certFile, keyFile string
	log               *slog.Logger

	mu                    sync.Mutex
	cert                  *tls.Certificate
	certStamp, keyStamp   fileStamp
	failedCert, failedKey fileStamp // last pair that did not load, so it is logged once
}

func newCertReloader(certFile, keyFile string, log *slog.Logger) (*certReloader, error) {
	r := &certReloader{certFile: certFile, keyFile: keyFile, log: log}
	r.certStamp, r.keyStamp = stat(certFile), stat(keyFile)
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("server.tls: %w", err)
	}
	r.cert = &cert
	return r, nil
}

// get implements tls.Config.GetCertificate. A pair that does not load (half written, or
// missing for a moment) leaves the previous certificate in use.
func (r *certReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cs, ks := stat(r.certFile), stat(r.keyFile)
	if cs == r.certStamp && ks == r.keyStamp {
		return r.cert, nil
	}
	cert, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		if cs != r.failedCert || ks != r.failedKey {
			r.failedCert, r.failedKey = cs, ks
			r.log.Warn("server.tls: keeping the previous certificate", "err", err)
		}
		return r.cert, nil
	}
	r.cert, r.certStamp, r.keyStamp = &cert, cs, ks
	r.log.Info("server.tls: certificate reloaded")
	return r.cert, nil
}
