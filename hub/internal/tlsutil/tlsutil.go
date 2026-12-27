package tlsutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Bundle struct {
	Dir               string
	CACertPEM         []byte
	ServerCertPEM     []byte
	TLSConfig         *tls.Config
	ServerFingerprint string // lowercase 64-char sha256 hex of server leaf DER
	CAFingerprint     string // lowercase 64-char sha256 hex of CA DER
	SASCode           string // 6-char uppercase human-verifiable code derived from server fingerprint
}

func FormatFingerprint(hexStr string) string {
	upper := strings.ToUpper(hexStr)
	var parts []string
	for i := 0; i < len(upper); i += 2 {
		end := i + 2
		if end > len(upper) {
			end = len(upper)
		}
		parts = append(parts, upper[i:end])
	}
	return strings.Join(parts, ":")
}

func DeriveSAS(hubFingerprintHex, deviceID string) string {
	h := sha256.Sum256([]byte(strings.ToLower(hubFingerprintHex) + "|" + deviceID))
	val := (uint32(h[0])<<16 | uint32(h[1])<<8 | uint32(h[2])) % 1000000
	return fmt.Sprintf("%06d", val)
}

func DiscoverLocalIPs() []net.IP {
	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	seen := map[string]bool{"127.0.0.1": true, "::1": true}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ips
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
				continue
			}
			key := ip.String()
			if !seen[key] {
				seen[key] = true
				ips = append(ips, ip)
			}
		}
	}
	return ips
}

func PreferredLANIP() string {
	for _, ip := range DiscoverLocalIPs() {
		if ip4 := ip.To4(); ip4 != nil && !ip4.IsLoopback() {
			return ip4.String()
		}
	}
	return "127.0.0.1"
}

func EnsureBundle(dir string, extraHosts []string) (*Bundle, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	caCertPath := filepath.Join(dir, "ca.crt")
	caKeyPath := filepath.Join(dir, "ca.key")
	srvCertPath := filepath.Join(dir, "server.crt")
	srvKeyPath := filepath.Join(dir, "server.key")

	var caCert *x509.Certificate
	var caKey *ecdsa.PrivateKey
	var caCertPEM []byte

	if fileExists(caCertPath) && fileExists(caKeyPath) {
		var err error
		caCertPEM, err = os.ReadFile(caCertPath)
		if err != nil {
			return nil, err
		}
		caKeyPEM, err := os.ReadFile(caKeyPath)
		if err != nil {
			return nil, err
		}
		caCert, err = parseCertPEM(caCertPEM)
		if err != nil {
			return nil, err
		}
		caKey, err = parseECKeyPEM(caKeyPEM)
		if err != nil {
			return nil, err
		}
	} else {
		var err error
		caKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		tmpl := &x509.Certificate{
			SerialNumber: serial,
			Subject: pkix.Name{
				CommonName:   "lumi-dock Local Root CA",
				Organization: []string{"lumi-dock"},
			},
			NotBefore:             time.Now().Add(-10 * time.Minute),
			NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
			BasicConstraintsValid: true,
			IsCA:                  true,
			MaxPathLen:            1,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &caKey.PublicKey, caKey)
		if err != nil {
			return nil, err
		}
		caCert, err = x509.ParseCertificate(der)
		if err != nil {
			return nil, err
		}
		caCertPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		keyDER, err := x509.MarshalECPrivateKey(caKey)
		if err != nil {
			return nil, err
		}
		caKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		if err := os.WriteFile(caCertPath, caCertPEM, 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(caKeyPath, caKeyPEM, 0o600); err != nil {
			return nil, err
		}
	}

	// Always ensure server cert covers current LAN IPs and is not expired.
	ips := DiscoverLocalIPs()
	dnsNames := []string{"localhost", "lumi-dock.local"}
	if hn, err := os.Hostname(); err == nil && hn != "" {
		dnsNames = append(dnsNames, hn, hn+".local")
	}
	for _, h := range extraHosts {
		if ip := net.ParseIP(h); ip != nil {
			ips = append(ips, ip)
		} else if h != "" {
			dnsNames = append(dnsNames, h)
		}
	}

	needGenServer := true
	var srvCertPEM, srvKeyPEM []byte
	var srvCert *x509.Certificate
	if fileExists(srvCertPath) && fileExists(srvKeyPath) {
		if cPEM, err := os.ReadFile(srvCertPath); err == nil {
			if kPEM, err := os.ReadFile(srvKeyPath); err == nil {
				if parsed, err := parseCertPEM(cPEM); err == nil && time.Now().Add(7*24*time.Hour).Before(parsed.NotAfter) {
					if coversAllIPs(parsed, ips) {
						srvCertPEM = cPEM
						srvKeyPEM = kPEM
						srvCert = parsed
						needGenServer = false
					}
				}
			}
		}
	}

	if needGenServer {
		srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		tmpl := &x509.Certificate{
			SerialNumber: serial,
			Subject: pkix.Name{
				CommonName:   "lumi-dock Hub",
				Organization: []string{"lumi-dock"},
			},
			NotBefore:             time.Now().Add(-10 * time.Minute),
			NotAfter:              time.Now().Add(820 * 24 * time.Hour),
			KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
			ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			BasicConstraintsValid: true,
			IPAddresses:           dedupIPs(ips),
			DNSNames:              dedupStrings(dnsNames),
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &srvKey.PublicKey, caKey)
		if err != nil {
			return nil, err
		}
		srvCert, err = x509.ParseCertificate(der)
		if err != nil {
			return nil, err
		}
		srvCertPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		keyDER, err := x509.MarshalECPrivateKey(srvKey)
		if err != nil {
			return nil, err
		}
		srvKeyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		if err := os.WriteFile(srvCertPath, srvCertPEM, 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(srvKeyPath, srvKeyPEM, 0o600); err != nil {
			return nil, err
		}
	}

	// Bundle server cert + CA cert for proper chain presentation
	chainPEM := append(append([]byte{}, srvCertPEM...), caCertPEM...)
	tlsCert, err := tls.X509KeyPair(chainPEM, srvKeyPEM)
	if err != nil {
		return nil, err
	}

	srvHash := sha256.Sum256(srvCert.Raw)
	caHash := sha256.Sum256(caCert.Raw)
	srvFP := hex.EncodeToString(srvHash[:])
	caFP := hex.EncodeToString(caHash[:])

	return &Bundle{
		Dir:               dir,
		CACertPEM:         caCertPEM,
		ServerCertPEM:     srvCertPEM,
		ServerFingerprint: srvFP,
		CAFingerprint:     caFP,
		SASCode:           DeriveSAS(srvFP, "hub"),
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{tlsCert},
		},
	}, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func parseCertPEM(data []byte) (*x509.Certificate, error) {
	blk, _ := pem.Decode(data)
	if blk == nil {
		return nil, fmt.Errorf("invalid cert pem")
	}
	return x509.ParseCertificate(blk.Bytes)
}

func parseECKeyPEM(data []byte) (*ecdsa.PrivateKey, error) {
	blk, _ := pem.Decode(data)
	if blk == nil {
		return nil, fmt.Errorf("invalid key pem")
	}
	return x509.ParseECPrivateKey(blk.Bytes)
}

func coversAllIPs(cert *x509.Certificate, want []net.IP) bool {
	have := map[string]bool{}
	for _, ip := range cert.IPAddresses {
		have[ip.String()] = true
	}
	for _, ip := range want {
		if !have[ip.String()] {
			return false
		}
	}
	return true
}

func dedupIPs(ips []net.IP) []net.IP {
	seen := map[string]bool{}
	var out []net.IP
	for _, ip := range ips {
		k := ip.String()
		if !seen[k] {
			seen[k] = true
			out = append(out, ip)
		}
	}
	return out
}

func dedupStrings(ss []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range ss {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
