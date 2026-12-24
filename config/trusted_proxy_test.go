package config

import (
	"crypto/tls"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	logrus "github.com/teslamotors/fleet-telemetry/logger"
)

var _ = Describe("Trusted proxy config", func() {
	var log *logrus.Logger

	BeforeEach(func() {
		log, _ = logrus.NoOpLogger()
	})

	It("is off by default", func() {
		c := &Config{TLS: &TLS{ServerCert: "server.crt", ServerKey: "server.key"}}
		Expect(c.TrustedProxyEnabled()).To(BeFalse())
		Expect(c.ServesTLS()).To(BeTrue())

		c.TrustedProxy = &TrustedProxy{ClientCertHeader: "X-Client-Cert"}
		Expect(c.TrustedProxyEnabled()).To(BeFalse())
		Expect(c.ServesTLS()).To(BeTrue())
	})

	It("serves plain HTTP without server cert and key", func() {
		c := &Config{TrustedProxy: &TrustedProxy{Enabled: true}}
		Expect(c.ServesTLS()).To(BeFalse())
		tlsConfig, err := c.ExtractServiceTLSConfig(log)
		Expect(err).NotTo(HaveOccurred())
		Expect(tlsConfig).To(BeNil())
	})

	It("serves TLS that only requests (never requires) client certificates when cert and key are set", func() {
		c := &Config{
			TLS:          &TLS{ServerCert: "server.crt", ServerKey: "server.key"},
			TrustedProxy: &TrustedProxy{Enabled: true},
		}
		Expect(c.ServesTLS()).To(BeTrue())
		tlsConfig, err := c.ExtractServiceTLSConfig(log)
		Expect(err).NotTo(HaveOccurred())
		Expect(tlsConfig.ClientAuth).To(Equal(tls.RequestClientCert))
	})

	It("defaults the header and allowed networks", func() {
		p := &TrustedProxy{Enabled: true}
		Expect(p.Header()).To(Equal(DefaultClientCertHeader))
		networks, err := p.Networks()
		Expect(err).NotTo(HaveOccurred())
		Expect(networks).To(HaveLen(2))
		Expect(networks[0].String()).To(Equal("127.0.0.1/32"))
		Expect(networks[1].String()).To(Equal("::1/128"))
	})

	It("rejects invalid allowed_cidrs", func() {
		p := &TrustedProxy{Enabled: true, AllowedCIDRs: []string{"10.0.0.0/8", "nope"}}
		_, err := p.Networks()
		Expect(err).To(MatchError(ContainSubstring(`invalid allowed_cidrs entry "nope"`)))
	})

	It("builds the client CA pool without a TLS block", func() {
		c := &Config{TrustedProxy: &TrustedProxy{Enabled: true}}
		pool, err := c.ClientCAPool(log)
		Expect(err).NotTo(HaveOccurred())
		Expect(pool.Subjects()).To(HaveLen(14)) //nolint:staticcheck
	})
})
