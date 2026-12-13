package streaming

import (
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/teslamotors/fleet-telemetry/config"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
)

// ErrDirectClientCertWithTrustedProxy is returned when trusted_proxy is enabled but a client
// presented a TLS client certificate straight to this server. That means vehicles can reach the
// server without going through the proxy, so a copied proxy config would be silently insecure.
var ErrDirectClientCertWithTrustedProxy = errors.New("received a TLS client certificate directly while trusted_proxy is enabled: " +
	"this server is reachable without the proxy. Disable trusted_proxy in the server config, " +
	"or make sure only the proxy can connect to this server")

// "[ +]" also accepts form-style escaping, where the spaces in the PEM markers became "+".
var pemCertRegexp = regexp.MustCompile(`-----BEGIN[ +]CERTIFICATE-----([A-Za-z0-9+/=\s]+?)-----END[ +]CERTIFICATE-----`)

// trustedProxy reads and verifies client certificates forwarded by a reverse proxy
type trustedProxy struct {
	header   string
	networks []*net.IPNet
	roots    *x509.CertPool
}

func newTrustedProxy(c *config.Config, logger *logrus.Logger) (*trustedProxy, error) {
	if !c.TrustedProxyEnabled() {
		return nil, nil
	}
	networks, err := c.TrustedProxy.Networks()
	if err != nil {
		return nil, err
	}
	roots, err := c.ClientCAPool(logger)
	if err != nil {
		return nil, err
	}
	return &trustedProxy{header: c.TrustedProxy.Header(), networks: networks, roots: roots}, nil
}

// clientCert returns the verified vehicle certificate forwarded by the proxy
func (p *trustedProxy) clientCert(r *http.Request) (*x509.Certificate, error) {
	if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
		return nil, ErrDirectClientCertWithTrustedProxy
	}
	if err := p.checkSource(r.RemoteAddr); err != nil {
		return nil, err
	}

	value := r.Header.Get(p.header)
	if value == "" {
		return nil, fmt.Errorf("trusted_proxy: missing %s header", p.header)
	}
	chain, err := parseForwardedCertChain(value)
	if err != nil {
		return nil, fmt.Errorf("trusted_proxy: invalid %s header: %v", p.header, err)
	}

	intermediates := x509.NewCertPool()
	for _, cert := range chain[1:] {
		intermediates.AddCert(cert)
	}
	verifiedChains, err := chain[0].Verify(x509.VerifyOptions{
		Roots:         p.roots,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	if err != nil {
		return nil, fmt.Errorf("trusted_proxy: forwarded client certificate not trusted: %v", err)
	}
	return verifiedChains[0][0], nil
}

func (p *trustedProxy) checkSource(remoteAddr string) error {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("trusted_proxy: cannot parse remote address %q", remoteAddr)
	}
	for _, network := range p.networks {
		if network.Contains(ip) {
			return nil
		}
	}
	return fmt.Errorf("trusted_proxy: request from %s is outside allowed_cidrs", ip)
}

// parseForwardedCertChain decodes a certificate chain (leaf first) as forwarded by common proxies:
// PEM, raw or URL-encoded, or comma-separated base64 DER.
func parseForwardedCertChain(value string) ([]*x509.Certificate, error) {
	value = strings.TrimSpace(value)
	if strings.Contains(value, "%") {
		unescaped, err := url.PathUnescape(value)
		if err != nil {
			return nil, err
		}
		value = unescaped
	}

	var ders [][]byte
	if strings.Contains(value, "-----BEGIN") {
		// Parsed by hand instead of pem.Decode: proxies often fold the PEM onto one line.
		for _, match := range pemCertRegexp.FindAllStringSubmatch(value, -1) {
			der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(match[1]), ""))
			if err != nil {
				return nil, err
			}
			ders = append(ders, der)
		}
	} else {
		for _, part := range strings.Split(value, ",") {
			part = strings.Join(strings.Fields(part), "")
			if part == "" {
				continue
			}
			der, err := base64.StdEncoding.DecodeString(part)
			if err != nil {
				return nil, err
			}
			ders = append(ders, der)
		}
	}
	if len(ders) == 0 {
		return nil, errors.New("no certificate found")
	}

	chain := make([]*x509.Certificate, 0, len(ders))
	for _, der := range ders {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, err
		}
		chain = append(chain, cert)
	}
	return chain, nil
}
