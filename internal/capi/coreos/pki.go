// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// k3sTLSDir is where k3s keeps its server PKI. Certificate authorities
// present there at first start are used instead of generated ones.
const k3sTLSDir = "/var/lib/rancher/k3s/server/tls/"

const (
	caValidity    = 10 * 365 * 24 * time.Hour
	adminValidity = 30 * 24 * time.Hour
	// clockSkew backdates certificates so a node whose clock lags still
	// accepts them.
	clockSkew = 5 * time.Minute
)

// KeyPair is a PEM-encoded certificate and private key.
type KeyPair struct {
	Cert []byte
	Key  []byte
}

// PKI is what the live node's k3s is started with and what the provider
// reaches it with: the certificate authorities k3s requires (all five, etcd
// included, even without etcd) and its service-account signing key, plus
// an admin client certificate issued from the client CA.
type PKI struct {
	ServerCA        KeyPair
	ClientCA        KeyPair
	RequestHeaderCA KeyPair
	EtcdPeerCA      KeyPair
	EtcdServerCA    KeyPair
	// ServiceKey is the RSA key k3s signs service-account tokens with.
	ServiceKey []byte
	// Admin is a system:masters client certificate signed by ClientCA. It
	// is issued again on every load and never persisted.
	Admin KeyPair
}

// caFiles names each certificate authority by its path under k3sTLSDir,
// which is also its provider-secrets key after SecretPrefix.
func (p *PKI) caFiles() map[string]*KeyPair {
	return map[string]*KeyPair{
		"server-ca":         &p.ServerCA,
		"client-ca":         &p.ClientCA,
		"request-header-ca": &p.RequestHeaderCA,
		"etcd/peer-ca":      &p.EtcdPeerCA,
		"etcd/server-ca":    &p.EtcdServerCA,
	}
}

const serviceKeyName = "service.key"

// GeneratePKI creates a fresh set of certificate authorities, a service
// key and an admin certificate.
func GeneratePKI(now time.Time) (*PKI, error) {
	p := &PKI{}
	for name, kp := range p.caFiles() {
		ca, err := newCA(strings.ReplaceAll(name, "/", "-"), now)
		if err != nil {
			return nil, fmt.Errorf("generating %s: %w", name, err)
		}
		*kp = ca
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("generating the service key: %w", err)
	}
	p.ServiceKey = pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	if err := p.issueAdmin(now); err != nil {
		return nil, err
	}
	return p, nil
}

// PKIFromSecrets loads the certificate authorities persisted under
// SecretPrefix and issues a new admin certificate. ok is false when the
// secrets hold none; a partial or unreadable set is an error rather than a
// reason to start over, which would make the node unreachable.
func PKIFromSecrets(secrets map[string]string, now time.Time) (*PKI, bool, error) {
	found := false
	for k := range secrets {
		if strings.HasPrefix(k, SecretPrefix) {
			found = true
			break
		}
	}
	if !found {
		return nil, false, nil
	}
	p := &PKI{}
	var missing []string
	get := func(name string) []byte {
		v := secrets[SecretPrefix+name]
		if v == "" {
			missing = append(missing, SecretPrefix+name)
		}
		return []byte(v)
	}
	for name, kp := range p.caFiles() {
		kp.Cert, kp.Key = get(name+".crt"), get(name+".key")
	}
	p.ServiceKey = get(serviceKeyName)
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, true, fmt.Errorf(
			"provider secrets hold a partial CoreOS bootstrap PKI: missing %s",
			strings.Join(missing, ", "),
		)
	}
	for name, kp := range p.caFiles() {
		if _, _, err := parseKeyPair(*kp); err != nil {
			return nil, true, fmt.Errorf("provider secret %s%s: %w", SecretPrefix, name, err)
		}
	}
	if err := p.issueAdmin(now); err != nil {
		return nil, true, err
	}
	return p, true, nil
}

// Secrets is the PKI as provider secrets: the certificate authorities and
// the service key under SecretPrefix.
func (p *PKI) Secrets() map[string]string {
	out := map[string]string{SecretPrefix + serviceKeyName: string(p.ServiceKey)}
	for name, kp := range p.caFiles() {
		out[SecretPrefix+name+".crt"] = string(kp.Cert)
		out[SecretPrefix+name+".key"] = string(kp.Key)
	}
	return out
}

// pkiFile is one file of the k3s PKI on the node.
type pkiFile struct {
	Path string
	Data []byte
	Mode int
}

// Files is the k3s PKI as node files: certificates 0644, keys 0600.
func (p *PKI) Files() []pkiFile {
	out := []pkiFile{{Path: k3sTLSDir + serviceKeyName, Data: p.ServiceKey, Mode: 0o600}}
	for name, kp := range p.caFiles() {
		out = append(out,
			pkiFile{Path: k3sTLSDir + name + ".crt", Data: kp.Cert, Mode: 0o644},
			pkiFile{Path: k3sTLSDir + name + ".key", Data: kp.Key, Mode: 0o600},
		)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// Kubeconfig is an admin kubeconfig for server, trusting the server CA.
func (p *PKI) Kubeconfig(server, name string) ([]byte, error) {
	if name == "" {
		name = defaultClusterName
	}
	user := name + "-admin"
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters[name] = &clientcmdapi.Cluster{
		Server:                   server,
		CertificateAuthorityData: p.ServerCA.Cert,
	}
	cfg.AuthInfos[user] = &clientcmdapi.AuthInfo{
		ClientCertificateData: p.Admin.Cert,
		ClientKeyData:         p.Admin.Key,
	}
	cfg.Contexts[name] = &clientcmdapi.Context{Cluster: name, AuthInfo: user}
	cfg.CurrentContext = name
	return clientcmd.Write(*cfg)
}

// issueAdmin signs a system:masters client certificate with the client CA.
func (p *PKI) issueAdmin(now time.Time) error {
	caCert, caKey, err := parseKeyPair(p.ClientCA)
	if err != nil {
		return fmt.Errorf("client CA: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generating the admin key: %w", err)
	}
	serial, err := newSerial()
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "system:admin",
			Organization: []string{"system:masters"},
		},
		NotBefore:   now.Add(-clockSkew),
		NotAfter:    now.Add(adminValidity),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		return fmt.Errorf("signing the admin certificate: %w", err)
	}
	keyPEM, err := encodeECKey(key)
	if err != nil {
		return err
	}
	p.Admin = KeyPair{
		Cert: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		Key:  keyPEM,
	}
	return nil
}

// newCA creates a self-signed ECDSA P-256 certificate authority.
func newCA(name string, now time.Time) (KeyPair, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return KeyPair{}, err
	}
	serial, err := newSerial()
	if err != nil {
		return KeyPair{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName: fmt.Sprintf("k3s-%s@%d", name, now.Unix()),
		},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.Add(caValidity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign |
			x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return KeyPair{}, err
	}
	keyPEM, err := encodeECKey(key)
	if err != nil {
		return KeyPair{}, err
	}
	return KeyPair{
		Cert: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		Key:  keyPEM,
	}, nil
}

func newSerial() (*big.Int, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("generating a serial: %w", err)
	}
	return serial, nil
}

func encodeECKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("encoding a key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

// parseKeyPair decodes a CA certificate and its key and checks they match.
func parseKeyPair(kp KeyPair) (*x509.Certificate, crypto.Signer, error) {
	block, _ := pem.Decode(kp.Cert)
	if block == nil {
		return nil, nil, errors.New("certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parsing the certificate: %w", err)
	}
	kb, _ := pem.Decode(kp.Key)
	if kb == nil {
		return nil, nil, errors.New("key is not PEM")
	}
	var signer crypto.Signer
	if k, err := x509.ParseECPrivateKey(kb.Bytes); err == nil {
		signer = k
	} else if k, err := x509.ParsePKCS8PrivateKey(kb.Bytes); err == nil {
		s, ok := k.(crypto.Signer)
		if !ok {
			return nil, nil, errors.New("key cannot sign")
		}
		signer = s
	} else if k, err := x509.ParsePKCS1PrivateKey(kb.Bytes); err == nil {
		signer = k
	} else {
		return nil, nil, fmt.Errorf("unsupported key type %q", kb.Type)
	}
	pub, ok := signer.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(cert.PublicKey) {
		return nil, nil, errors.New("key does not match the certificate")
	}
	return cert, signer, nil
}
