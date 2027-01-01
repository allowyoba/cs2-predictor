package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"cybersport-predictor/internal/platform/matchcard"
)

func TestMediaTLS(t *testing.T) {
	if c, e := mediaTLS("", roleAPI); c != nil || e != nil {
		t.Fatal("default")
	}
	if _, e := mediaTLS(t.TempDir(), roleAPI); e != errMediaTLS {
		t.Fatal("missing files")
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	key := func() *ecdsa.PrivateKey {
		k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		return k
	}
	root := key()
	sign := func(cert *x509.Certificate, k *ecdsa.PrivateKey) []byte {
		raw, e := x509.CreateCertificate(rand.Reader, cert, ca, &k.PublicKey, root)
		if e != nil {
			t.Fatal(e)
		}
		return raw
	}
	serial := int64(1)
	issue := func(name runtimeRole, expired bool) string {
		serial++
		k := key()
		dir := t.TempDir()
		write := func(file, kind string, data []byte) {
			if e := os.WriteFile(filepath.Join(dir, file+".pem"), pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); e != nil {
				t.Fatal(e)
			}
		}
		write("ca", "CERTIFICATE", sign(ca, root))
		der, e := x509.MarshalECPrivateKey(k)
		if e != nil {
			t.Fatal(e)
		}
		write("key", "EC PRIVATE KEY", der)
		end := ca.NotAfter
		if expired {
			end = now.Add(-time.Minute)
		}
		write("cert", "CERTIFICATE", sign(&x509.Certificate{SerialNumber: big.NewInt(serial), DNSNames: []string{string(name)}, NotBefore: ca.NotBefore, NotAfter: end}, k))
		return dir
	}
	if _, e := mediaTLS(issue(roleAPI, true), roleAPI); e != errMediaTLS {
		t.Fatal("expired")
	}
	if _, e := mediaTLS(issue(roleDelivery, false), roleAPI); e != errMediaTLS {
		t.Fatal("wrong role")
	}
	config := func(role runtimeRole) *tls.Config {
		c, e := mediaTLS(issue(role, false), role)
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	render := httptest.NewUnstartedServer(authorizeMedia(matchcard.RenderHandler("test")))
	render.TLS = config(roleMedia)
	render.StartTLS()
	defer render.Close()
	for _, role := range []runtimeRole{roleAPI, roleDelivery} {
		client := matchcard.NewRemoteRenderer(render.URL, "test", config(role))
		if _, e := client.Render(t.Context(), matchcard.Scene{Kind: "match", First: "A", Second: "B"}, false); e != nil {
			t.Fatal(e)
		}
	}
	srv := httptest.NewUnstartedServer(authorizeMedia(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = config(roleMedia)
	srv.StartTLS()
	defer srv.Close()
	check := func(c *tls.Config, path string, want int) {
		t.Helper()
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: c}, Timeout: time.Second * 3}
		defer client.CloseIdleConnections()
		res, e := client.Get(srv.URL + path)
		if e != nil {
			if want != 0 {
				t.Fatal(e)
			}
			return
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != want {
			t.Fatalf("status %d want %d", res.StatusCode, want)
		}
	}
	check(config(roleAPI), matchcard.RenderPath, 204)
	check(config(roleDelivery), matchcard.RenderPath, 204)
	check(config("probe"), "/healthz/ready", 204)
	check(config("probe"), matchcard.RenderPath, 403)
	check(config(roleGame), matchcard.RenderPath, 403)
	bad := config(roleAPI)
	bad.ServerName = "other"
	check(bad, matchcard.RenderPath, 0)
	bad = config(roleAPI)
	bad.Certificates = nil
	check(bad, matchcard.RenderPath, 0)
	bad = config(roleAPI)
	bad.RootCAs = x509.NewCertPool()
	check(bad, matchcard.RenderPath, 0)
}
