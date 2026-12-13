package streaming_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/gorilla/websocket"

	"github.com/teslamotors/fleet-telemetry/config"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/messages"
	"github.com/teslamotors/fleet-telemetry/metrics/adapter/noop"
	"github.com/teslamotors/fleet-telemetry/server/airbrake"
	"github.com/teslamotors/fleet-telemetry/server/streaming"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

var serialCounter int64 = 100

func issueCert(template *x509.Certificate, parent *testCA) *testCA {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	Expect(err).NotTo(HaveOccurred())
	serialCounter++
	template.SerialNumber = big.NewInt(serialCounter)
	template.NotBefore = time.Now().Add(-time.Hour)
	template.NotAfter = time.Now().Add(time.Hour)

	parentCert, parentKey := template, key
	if parent != nil {
		parentCert, parentKey = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parentCert, &key.PublicKey, parentKey)
	Expect(err).NotTo(HaveOccurred())
	cert, err := x509.ParseCertificate(der)
	Expect(err).NotTo(HaveOccurred())
	return &testCA{cert: cert, key: key}
}

func newCA(commonName string, parent *testCA) *testCA {
	return issueCert(&x509.Certificate{
		Subject:               pkix.Name{CommonName: commonName},
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}, parent)
}

func newVehicleCert(vin string, issuer *testCA) *testCA {
	return issueCert(&x509.Certificate{
		Subject:     pkix.Name{CommonName: vin},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, issuer)
}

func pemOf(certs ...*x509.Certificate) string {
	var b strings.Builder
	for _, c := range certs {
		_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	return b.String()
}

type proxyFixture struct {
	root         *testCA
	intermediate *testCA
	vehicle      *testCA
	caFile       string
}

func newProxyFixture() *proxyFixture {
	root := newCA("Test Vehicle Root CA", nil)
	// The issuer CN must be one fleet-telemetry knows, so the identity resolves to vehicle_device
	intermediate := newCA("Tesla Issuing CA", root)
	vehicle := newVehicleCert("5YJ3TESTVIN000001", intermediate)

	caFile := filepath.Join(GinkgoT().TempDir(), "ca.pem")
	Expect(os.WriteFile(caFile, []byte(pemOf(root.cert)), 0o600)).To(Succeed())
	return &proxyFixture{root: root, intermediate: intermediate, vehicle: vehicle, caFile: caFile}
}

func proxyConfig(caFile string, proxy *config.TrustedProxy) *config.Config {
	return &config.Config{
		RateLimit: &config.RateLimit{
			MessageLimit:              1,
			MessageIntervalTimeSecond: 1 * time.Second,
		},
		MetricCollector: noop.NewCollector(),
		TLS:             &config.TLS{CAFile: caFile},
		TrustedProxy:    proxy,
	}
}

func dialWithHeader(handler http.Handler, header http.Header) *websocket.Conn {
	srv := httptest.NewServer(handler)
	DeferCleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	u.Scheme = "ws"
	dialer := &websocket.Dialer{HandshakeTimeout: 1 * time.Second}
	conn, _, err := dialer.Dial(u.String(), header)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(conn.Close)
	return conn
}

func expectClosed(conn *websocket.Conn) {
	Expect(conn.SetReadDeadline(time.Now().Add(1 * time.Second))).To(Succeed())
	_, _, err := conn.ReadMessage()
	Expect(err).To(HaveOccurred())
	Expect(websocket.IsCloseError(err) || strings.Contains(err.Error(), "EOF") || strings.Contains(err.Error(), "reset")).To(BeTrue(), err.Error())
}

func sendRecord(conn *websocket.Conn) {
	streamMsg := messages.StreamMessage{
		TXID:         []byte("test-txid"),
		SenderID:     []byte("vehicle_device.ignored"),
		DeviceID:     []byte("ignored"),
		DeviceType:   []byte("vehicle_device"),
		MessageTopic: []byte("V"),
		Payload:      []byte{},
	}
	msgBytes, err := streamMsg.ToBytes()
	Expect(err).NotTo(HaveOccurred())
	Expect(conn.WriteMessage(websocket.BinaryMessage, msgBytes)).To(Succeed())
}

var _ = Describe("Trusted proxy", func() {
	var (
		fixture *proxyFixture
		spy     *spyProducer
		logger  *logrus.Logger
	)

	BeforeEach(func() {
		fixture = newProxyFixture()
		spy = &spyProducer{captured: make(chan *telemetry.Record, 1)}
		logger, _ = logrus.NoOpLogger()
	})

	newHandler := func(conf *config.Config) http.Handler {
		_, s, err := streaming.InitServer(conf, airbrake.NewAirbrakeHandler(nil), map[string][]telemetry.Producer{"V": {spy}}, logger, streaming.NewSocketRegistry())
		Expect(err).NotTo(HaveOccurred())
		return http.HandlerFunc(s.ServeBinaryWs(conf))
	}

	expectVin := func(conn *websocket.Conn, vin string) {
		sendRecord(conn)
		var record *telemetry.Record
		Eventually(spy.captured).Should(Receive(&record))
		Expect(record.Vin).To(Equal(vin))
	}

	It("takes the identity from a percent-encoded PEM chain (nginx $ssl_client_escaped_cert)", func() {
		conf := proxyConfig(fixture.caFile, &config.TrustedProxy{Enabled: true})
		header := http.Header{}
		header.Set(config.DefaultClientCertHeader, url.PathEscape(pemOf(fixture.vehicle.cert, fixture.intermediate.cert)))
		expectVin(dialWithHeader(newHandler(conf), header), "5YJ3TESTVIN000001")
	})

	It("takes the identity from a form-encoded PEM chain", func() {
		conf := proxyConfig(fixture.caFile, &config.TrustedProxy{Enabled: true})
		header := http.Header{}
		header.Set(config.DefaultClientCertHeader, url.QueryEscape(pemOf(fixture.vehicle.cert, fixture.intermediate.cert)))
		expectVin(dialWithHeader(newHandler(conf), header), "5YJ3TESTVIN000001")
	})

	It("takes the identity from comma-separated base64 DER in a custom header (Caddy/Traefik)", func() {
		conf := proxyConfig(fixture.caFile, &config.TrustedProxy{Enabled: true, ClientCertHeader: "X-Forwarded-Tls-Client-Cert"})
		header := http.Header{}
		header.Set("X-Forwarded-Tls-Client-Cert",
			base64.StdEncoding.EncodeToString(fixture.vehicle.cert.Raw)+","+base64.StdEncoding.EncodeToString(fixture.intermediate.cert.Raw))
		expectVin(dialWithHeader(newHandler(conf), header), "5YJ3TESTVIN000001")
	})

	It("accepts PEM folded onto a single line", func() {
		conf := proxyConfig(fixture.caFile, &config.TrustedProxy{Enabled: true})
		header := http.Header{}
		header.Set(config.DefaultClientCertHeader, strings.ReplaceAll(pemOf(fixture.vehicle.cert, fixture.intermediate.cert), "\n", " "))
		expectVin(dialWithHeader(newHandler(conf), header), "5YJ3TESTVIN000001")
	})

	It("rejects a request without the header", func() {
		conf := proxyConfig(fixture.caFile, &config.TrustedProxy{Enabled: true})
		expectClosed(dialWithHeader(newHandler(conf), nil))
		Consistently(spy.captured, 200*time.Millisecond).ShouldNot(Receive())
	})

	It("rejects a forwarded certificate that does not chain to a trusted CA", func() {
		otherRoot := newCA("Attacker Root", nil)
		otherIntermediate := newCA("Tesla Issuing CA", otherRoot)
		forged := newVehicleCert("5YJ3TESTVIN000001", otherIntermediate)

		conf := proxyConfig(fixture.caFile, &config.TrustedProxy{Enabled: true})
		header := http.Header{}
		header.Set(config.DefaultClientCertHeader, url.QueryEscape(pemOf(forged.cert, otherIntermediate.cert)))
		expectClosed(dialWithHeader(newHandler(conf), header))
	})

	It("rejects a forwarded leaf without its intermediate when only the root is trusted", func() {
		conf := proxyConfig(fixture.caFile, &config.TrustedProxy{Enabled: true})
		header := http.Header{}
		header.Set(config.DefaultClientCertHeader, url.QueryEscape(pemOf(fixture.vehicle.cert)))
		expectClosed(dialWithHeader(newHandler(conf), header))
	})

	It("rejects requests from outside allowed_cidrs", func() {
		conf := proxyConfig(fixture.caFile, &config.TrustedProxy{Enabled: true, AllowedCIDRs: []string{"10.0.0.0/8"}})
		header := http.Header{}
		header.Set(config.DefaultClientCertHeader, url.QueryEscape(pemOf(fixture.vehicle.cert, fixture.intermediate.cert)))
		expectClosed(dialWithHeader(newHandler(conf), header))
	})

	It("rejects a client that presents a TLS client certificate directly while proxy mode is on", func() {
		conf := proxyConfig(fixture.caFile, &config.TrustedProxy{Enabled: true})
		header := http.Header{}
		header.Set(config.DefaultClientCertHeader, url.QueryEscape(pemOf(fixture.vehicle.cert, fixture.intermediate.cert)))
		tlsState := &tls.ConnectionState{PeerCertificates: []*x509.Certificate{fixture.vehicle.cert}}
		expectClosed(dialWithHeader(withTLSState(newHandler(conf), tlsState), header))
		Consistently(spy.captured, 200*time.Millisecond).ShouldNot(Receive())
	})

	It("ignores the header when proxy mode is off (default)", func() {
		conf := proxyConfig(fixture.caFile, nil)
		header := http.Header{}
		header.Set(config.DefaultClientCertHeader, url.QueryEscape(pemOf(fixture.vehicle.cert, fixture.intermediate.cert)))
		expectClosed(dialWithHeader(newHandler(conf), header))
		Consistently(spy.captured, 200*time.Millisecond).ShouldNot(Receive())
	})

	It("fails to start with an invalid allowed_cidrs entry", func() {
		conf := proxyConfig(fixture.caFile, &config.TrustedProxy{Enabled: true, AllowedCIDRs: []string{"not-a-cidr"}})
		_, _, err := streaming.InitServer(conf, airbrake.NewAirbrakeHandler(nil), map[string][]telemetry.Producer{}, logger, streaming.NewSocketRegistry())
		Expect(err).To(MatchError(ContainSubstring("allowed_cidrs")))
	})
})
