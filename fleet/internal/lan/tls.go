package lan

import (
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"time"
)

// errPeerKey is the handshake's error for a client key that is not given
// in. It names nothing about the host.
var errPeerKey = errors.New("this key is not given in")

// ServerTLS is the listener's TLS: TLS 1.3 only, cert as its certificate,
// and a client certificate required whose key is P-256 and known.
func ServerTLS(cert tls.Certificate, known func(keyID string) bool) *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{cert},
		ClientAuth:             tls.RequireAnyClientCert,
		SessionTicketsDisabled: true,
		NextProtos:             []string{"http/1.1"},
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errPeerKey
			}
			leaf, err := x509.ParseCertificate(raw[0])
			if err != nil || !isP256(leaf.PublicKey) {
				return errPeerKey
			}
			id, err := KeyID(leaf.PublicKey)
			if err != nil || known == nil || !known(id) {
				return errPeerKey
			}
			return nil
		},
	}
}

// PeerKeyID is the KeyID of the client's certificate on a connection
// ServerTLS let in.
func PeerKeyID(cs *tls.ConnectionState) (string, bool) {
	if cs == nil || !cs.HandshakeComplete || len(cs.PeerCertificates) == 0 {
		return "", false
	}
	pub := cs.PeerCertificates[0].PublicKey
	if !isP256(pub) {
		return "", false
	}
	id, err := KeyID(pub)
	return id, err == nil
}

// ClientTLS is a device's TLS to the host whose key is hostKeyID: TLS 1.3
// only, the host's certificate taken for its key alone, and key shown in a
// new self-signed certificate.
func ClientTLS(key *ecdsa.PrivateKey, hostKeyID string) (*tls.Config, error) {
	cert, err := Certificate(key, time.Now())
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{cert},
		InsecureSkipVerify: true, // VerifyConnection checks the host's key instead.
		NextProtos:         []string{"http/1.1"},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("not the host's key")
			}
			id, err := KeyID(cs.PeerCertificates[0].PublicKey)
			if err != nil || hostKeyID == "" || id != hostKeyID {
				return errors.New("not the host's key")
			}
			return nil
		},
	}, nil
}
