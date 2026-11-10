// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
)

func mustCert(t *testing.T, raw []byte) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatalf("not a PEM certificate: %q", raw)
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func testPKI(t *testing.T) *PKI {
	t.Helper()
	p, err := GeneratePKI(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGeneratePKI_CertificateAuthorities(t *testing.T) {
	p := testPKI(t)
	for name, kp := range p.caFiles() {
		c := mustCert(t, kp.Cert)
		if !c.IsCA || !c.BasicConstraintsValid {
			t.Errorf("%s is not a CA", name)
		}
		want := x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature
		if c.KeyUsage != want {
			t.Errorf("%s key usage = %v, want %v", name, c.KeyUsage, want)
		}
		pub, ok := c.PublicKey.(*ecdsa.PublicKey)
		if !ok || pub.Curve != elliptic.P256() {
			t.Errorf("%s is not ECDSA P-256", name)
		}
		if err := c.CheckSignatureFrom(c); err != nil {
			t.Errorf("%s is not self-signed: %v", name, err)
		}
		if _, _, err := parseKeyPair(*kp); err != nil {
			t.Errorf("%s key: %v", name, err)
		}
	}
	block, _ := pem.Decode(p.ServiceKey)
	if block == nil || block.Type != "RSA PRIVATE KEY" {
		t.Fatal("service key must be a PEM RSA key")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil || key.N.BitLen() != 2048 {
		t.Errorf("service key: %v", err)
	}
}

func TestGeneratePKI_AdminVerifiesAgainstClientCA(t *testing.T) {
	p := testPKI(t)
	admin := mustCert(t, p.Admin.Cert)
	if admin.Subject.CommonName != "system:admin" ||
		len(admin.Subject.Organization) != 1 || admin.Subject.Organization[0] != "system:masters" {
		t.Errorf("admin subject = %v", admin.Subject)
	}
	clientCAs := x509.NewCertPool()
	clientCAs.AddCert(mustCert(t, p.ClientCA.Cert))
	if _, err := admin.Verify(x509.VerifyOptions{
		Roots:     clientCAs,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Errorf("admin certificate does not verify against the client CA: %v", err)
	}
	serverCAs := x509.NewCertPool()
	serverCAs.AddCert(mustCert(t, p.ServerCA.Cert))
	if _, err := admin.Verify(x509.VerifyOptions{
		Roots:     serverCAs,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err == nil {
		t.Error("the admin certificate must be signed by the client CA, not the server CA")
	}
	key, err := x509.ParseECPrivateKey(func() []byte {
		b, _ := pem.Decode(p.Admin.Key)
		return b.Bytes
	}())
	if err != nil || !key.PublicKey.Equal(admin.PublicKey) {
		t.Errorf("admin key does not match its certificate: %v", err)
	}
}

func TestPKI_Kubeconfig(t *testing.T) {
	p := testPKI(t)
	raw, err := p.Kubeconfig("https://10.0.0.50:6443", "bm-bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx := cfg.Contexts[cfg.CurrentContext]
	if ctx == nil {
		t.Fatalf("no current context: %s", raw)
	}
	cluster, user := cfg.Clusters[ctx.Cluster], cfg.AuthInfos[ctx.AuthInfo]
	if cluster.Server != "https://10.0.0.50:6443" ||
		!bytes.Equal(cluster.CertificateAuthorityData, p.ServerCA.Cert) {
		t.Errorf("cluster = %+v", cluster)
	}
	if !bytes.Equal(user.ClientCertificateData, p.Admin.Cert) ||
		!bytes.Equal(user.ClientKeyData, p.Admin.Key) {
		t.Error("the kubeconfig authenticates with the admin certificate")
	}
}

func TestPKI_SecretsRoundTrip(t *testing.T) {
	p := testPKI(t)
	secrets := p.Secrets()
	if len(secrets) != 11 {
		t.Errorf("want 5 CA pairs and the service key, got %d keys", len(secrets))
	}
	for k := range secrets {
		if !strings.HasPrefix(k, SecretPrefix) {
			t.Errorf("key %q lacks %q", k, SecretPrefix)
		}
		if strings.Contains(k, "admin") {
			t.Errorf("the admin certificate is issued per run, never persisted: %q", k)
		}
	}
	// Other providers' secrets may sit next to them.
	secrets["bm-ca/tls.crt"] = "x"

	got, ok, err := PKIFromSecrets(secrets, time.Now())
	if err != nil || !ok {
		t.Fatalf("PKIFromSecrets = %v, %v", ok, err)
	}
	for name, kp := range p.caFiles() {
		if !bytes.Equal(got.caFiles()[name].Cert, kp.Cert) ||
			!bytes.Equal(got.caFiles()[name].Key, kp.Key) {
			t.Errorf("%s differs after the round trip", name)
		}
	}
	if !bytes.Equal(got.ServiceKey, p.ServiceKey) {
		t.Error("service key differs after the round trip")
	}
	if bytes.Equal(got.Admin.Cert, p.Admin.Cert) {
		t.Error("a load issues a new admin certificate")
	}
	clientCAs := x509.NewCertPool()
	clientCAs.AddCert(mustCert(t, p.ClientCA.Cert))
	if _, err := mustCert(t, got.Admin.Cert).Verify(x509.VerifyOptions{
		Roots:     clientCAs,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Errorf("the reissued admin certificate does not verify: %v", err)
	}
}

func TestPKIFromSecrets_NoneOrBroken(t *testing.T) {
	if p, ok, err := PKIFromSecrets(
		map[string]string{"bm-talos/bundle": "x"},
		time.Now(),
	); p != nil || ok || err != nil {
		t.Errorf("no coreos keys: %v %v %v", p, ok, err)
	}
	secrets := testPKI(t).Secrets()
	delete(secrets, SecretPrefix+"etcd/peer-ca.key")
	if _, ok, err := PKIFromSecrets(secrets, time.Now()); !ok || err == nil ||
		!strings.Contains(err.Error(), "etcd/peer-ca.key") {
		t.Errorf("a partial set is an error naming what is missing: %v %v", ok, err)
	}
	secrets = testPKI(t).Secrets()
	secrets[SecretPrefix+"client-ca.key"] = testPKI(t).Secrets()[SecretPrefix+"client-ca.key"]
	if _, _, err := PKIFromSecrets(secrets, time.Now()); err == nil ||
		!strings.Contains(err.Error(), "does not match") {
		t.Errorf("a key that does not match its certificate: %v", err)
	}
}

func TestPKI_Files(t *testing.T) {
	files := testPKI(t).Files()
	want := map[string]int{
		"server-ca.crt": 0o644, "server-ca.key": 0o600,
		"client-ca.crt": 0o644, "client-ca.key": 0o600,
		"request-header-ca.crt": 0o644, "request-header-ca.key": 0o600,
		"etcd/peer-ca.crt": 0o644, "etcd/peer-ca.key": 0o600,
		"etcd/server-ca.crt": 0o644, "etcd/server-ca.key": 0o600,
		"service.key": 0o600,
	}
	if len(files) != len(want) {
		t.Fatalf("got %d files, want %d", len(files), len(want))
	}
	for _, f := range files {
		rel := strings.TrimPrefix(f.Path, "/var/lib/rancher/k3s/server/tls/")
		mode, ok := want[rel]
		if !ok || f.Path == rel {
			t.Errorf("unexpected file %s", f.Path)
			continue
		}
		if f.Mode != mode || len(f.Data) == 0 {
			t.Errorf("%s: mode %o, %d bytes", f.Path, f.Mode, len(f.Data))
		}
	}
}
