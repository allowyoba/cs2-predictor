package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"os"

	"cybersport-predictor/internal/platform/matchcard"
)

var errMediaTLS = errors.New("invalid media TLS credentials")

func mediaTLS(dir string, role runtimeRole) (*tls.Config, error) {
	if dir == "" {
		return nil, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errMediaTLS
	}
	defer func() { _ = root.Close() }()
	pem, err := root.ReadFile("ca.pem")
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		return nil, errMediaTLS
	}
	cert, err := root.ReadFile("cert.pem")
	if err != nil {
		return nil, errMediaTLS
	}
	key, err := root.ReadFile("key.pem")
	if err != nil {
		return nil, errMediaTLS
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil || pair.Leaf == nil {
		return nil, errMediaTLS
	}
	usage := x509.ExtKeyUsageClientAuth
	if role == roleMedia {
		usage = x509.ExtKeyUsageServerAuth
	}
	chain := x509.NewCertPool()
	for _, raw := range pair.Certificate[1:] {
		cert, e := x509.ParseCertificate(raw)
		if e != nil {
			return nil, errMediaTLS
		}
		chain.AddCert(cert)
	}
	if _, err = pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: chain, DNSName: string(role), KeyUsages: []x509.ExtKeyUsage{usage}}); err != nil {
		return nil, errMediaTLS
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}}
	if role == roleMedia {
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
		cfg.ClientCAs = roots
	} else {
		cfg.ServerName = "media"
		cfg.RootCAs = roots
	}
	return cfg, nil
}

func authorizeMedia(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && len(r.TLS.VerifiedChains) > 0 {
			leaf := r.TLS.VerifiedChains[0][0]
			if (r.URL.Path == matchcard.RenderPath && (leaf.VerifyHostname("api") == nil || leaf.VerifyHostname("delivery") == nil)) ||
				((r.URL.Path == "/healthz/ready" || r.URL.Path == "/metrics") && leaf.VerifyHostname("probe") == nil) {
				next.ServeHTTP(w, r)
				return
			}
		}
		w.WriteHeader(http.StatusForbidden)
	})
}
