package streaming_test

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"net/http"
	"net/http/httptest"
	"net/url"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/gorilla/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/protobuf/proto"

	"github.com/teslamotors/fleet-telemetry/config"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/messages"
	"github.com/teslamotors/fleet-telemetry/protos"
	"github.com/teslamotors/fleet-telemetry/server/airbrake"
	"github.com/teslamotors/fleet-telemetry/server/streaming"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

// withTLSState wraps a handler to inject a tls.ConnectionState into each request,
// simulating an mTLS connection for testing without actual TLS transport.
func withTLSState(handler http.Handler, tlsState *tls.ConnectionState) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.TLS = tlsState
		handler.ServeHTTP(w, r)
	})
}

func makeCert(commonName, issuerCommonName string) *x509.Certificate {
	return &x509.Certificate{
		Subject: pkix.Name{CommonName: commonName},
		Issuer:  pkix.Name{CommonName: issuerCommonName},
	}
}

type spyProducer struct {
	captured chan *telemetry.Record
}

func (p *spyProducer) Close() error                                    { return nil }
func (p *spyProducer) Produce(entry *telemetry.Record)                 { p.captured <- entry }
func (p *spyProducer) ProcessReliableAck(_ *telemetry.Record)          {}
func (p *spyProducer) ReportError(_ string, _ error, _ logrus.LogInfo) {}

func signalCounts(topic, vin string) map[string]float64 {
	counts := make(map[string]float64)
	families, err := prometheus.DefaultGatherer.Gather()
	Expect(err).NotTo(HaveOccurred())
	for _, family := range families {
		name := family.GetName()
		if name != "signal_count" && name != "vin_signal_count" && name != "rate_limit_exceeded_total" {
			continue
		}
		for _, metric := range family.Metric {
			labels := make(map[string]string)
			for _, label := range metric.Label {
				labels[label.GetName()] = label.GetValue()
			}
			if name == "rate_limit_exceeded_total" {
				if labels["device_id"] == vin && labels["txtype"] == topic {
					counts[name] = metric.GetCounter().GetValue()
				}
			} else if labels["record_type"] == topic && (name == "signal_count" || labels["vin"] == vin) {
				counts[name] = metric.GetGauge().GetValue()
			}
		}
	}
	return counts
}

var _ = Describe("Socket handler test", func() {

	var producerRules map[string][]telemetry.Producer

	AfterEach(func() {
		type Closer interface {
			Close() error
		}

		for _, typeProducers := range producerRules {
			for _, producer := range typeProducers {
				if closer, ok := producer.(Closer); ok {
					err := closer.Close()
					Expect(err).NotTo(HaveOccurred())
				}
			}
		}
	})

	DescribeTable("incoming signal usage", func(topic string, limit *config.RateLimit, tracked bool, sent, dispatched, exceeded int) {
		const vin = "device-1"
		conf := CreateTestConfig()
		conf.RateLimit = limit
		conf.AckChan = make(chan *telemetry.Record)
		defer close(conf.AckChan)
		if tracked {
			conf.VinsSignalTrackingEnabled = []string{vin}
		}
		spy := &spyProducer{captured: make(chan *telemetry.Record, sent)}
		producerRules = map[string][]telemetry.Producer{topic: {spy}}
		logger, _ := logrus.NoOpLogger()
		_, s, err := streaming.InitServer(conf, airbrake.NewAirbrakeHandler(nil), producerRules, logger, streaming.NewSocketRegistry())
		Expect(err).NotTo(HaveOccurred())

		cert := makeCert(vin, "TeslaMotors")
		state := &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}}
		done := make(chan struct{})
		srv := httptest.NewServer(withTLSState(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(done)
			s.ServeBinaryWs(conf)(w, r)
		}), state))
		defer srv.Close()
		u, err := url.Parse(srv.URL)
		Expect(err).NotTo(HaveOccurred())
		u.Scheme = "ws"
		conn, _, err := websocket.DefaultDialer.Dial(u.String(), nil)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = conn.Close() }()

		var signals proto.Message = &protos.Payload{Data: []*protos.Datum{
			{Key: protos.Field_VehicleName}, {Key: protos.Field_Version},
		}}
		if topic == "alerts" {
			signals = &protos.VehicleAlerts{Alerts: []*protos.VehicleAlert{{}, {}}}
		}
		payload, err := proto.Marshal(signals)
		Expect(err).NotTo(HaveOccurred())
		msg := messages.StreamMessage{TXID: []byte("test"), SenderID: []byte(vin), MessageTopic: []byte(topic), Payload: payload}
		raw, err := msg.ToBytes()
		Expect(err).NotTo(HaveOccurred())

		before := signalCounts(topic, vin)
		Expect(conn.SetReadDeadline(time.Now().Add(5 * time.Second))).To(Succeed())
		for i := range sent {
			Expect(conn.WriteMessage(websocket.BinaryMessage, raw)).To(Succeed())
			if i < dispatched {
				_, reply, err := conn.ReadMessage()
				Expect(err).NotTo(HaveOccurred())
				ack, err := messages.StreamAckMessageFromBytes(reply)
				Expect(err).NotTo(HaveOccurred())
				Expect(ack.TXID).To(Equal(msg.TXID))
			}
		}
		// Wait for the reader to finish, including messages dropped without an ACK.
		Expect(conn.WriteMessage(websocket.CloseMessage, nil)).To(Succeed())
		Eventually(done).Should(BeClosed())
		Expect(spy.captured).To(HaveLen(dispatched))
		after := signalCounts(topic, vin)
		Expect(after["rate_limit_exceeded_total"] - before["rate_limit_exceeded_total"]).To(Equal(float64(exceeded)))
		Expect(after["signal_count"] - before["signal_count"]).To(Equal(float64(2 * sent)))
		wantVIN := 0
		if tracked {
			wantVIN = 2 * sent
		}
		Expect(after["vin_signal_count"] - before["vin_signal_count"]).To(Equal(float64(wantVIN)))
	},
		Entry("counts signals for a tracked VIN", "V", nil, true, 1, 1, 0),
		Entry("counts alerts for a tracked VIN", "alerts", nil, true, 1, 1, 0),
		Entry("only updates the total for an untracked VIN", "V", nil, false, 1, 1, 0),
		Entry("counts dropped messages with rate limiting enabled", "V", &config.RateLimit{
			Enabled: true, MessageLimit: 1, MessageIntervalTimeSecond: time.Minute,
		}, true, 2, 1, 1),
		Entry("counts messages above the default limit only once", "V", nil, true, 101, 101, 1),
	)

	It("ServeBinaryWs closes connection when TLS state is missing", func() {
		logger, _ := logrus.NoOpLogger()
		conf := &config.Config{
			RateLimit: &config.RateLimit{
				MessageLimit:              1,
				MessageIntervalTimeSecond: 1 * time.Second,
			},
			MetricCollector: testMetrics,
		}

		registry := streaming.NewSocketRegistry()
		producerRules = make(map[string][]telemetry.Producer)
		_, s, err := streaming.InitServer(conf, airbrake.NewAirbrakeHandler(nil), producerRules, logger, registry)
		Expect(err).NotTo(HaveOccurred())

		// No TLS state injected, simulates a non-mTLS connection
		srv := httptest.NewServer(http.HandlerFunc(s.ServeBinaryWs(conf)))
		defer srv.Close()
		u, _ := url.Parse(srv.URL)
		u.Scheme = "ws"

		dialer := &websocket.Dialer{HandshakeTimeout: 1 * time.Second}
		conn, _, err := dialer.Dial(u.String(), nil)
		Expect(err).NotTo(HaveOccurred())

		// Server should close the connection due to missing TLS state
		err = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
		Expect(err).NotTo(HaveOccurred())
		_, _, err = conn.ReadMessage()
		Expect(err).To(HaveOccurred())
		_ = conn.Close()
	})

	It("ServeBinaryWs closes connection when VerifiedChains is empty", func() {
		logger, _ := logrus.NoOpLogger()
		conf := &config.Config{
			RateLimit: &config.RateLimit{
				MessageLimit:              1,
				MessageIntervalTimeSecond: 1 * time.Second,
			},
			MetricCollector: testMetrics,
		}

		registry := streaming.NewSocketRegistry()
		producerRules = make(map[string][]telemetry.Producer)
		_, s, err := streaming.InitServer(conf, airbrake.NewAirbrakeHandler(nil), producerRules, logger, registry)
		Expect(err).NotTo(HaveOccurred())

		// TLS state with PeerCertificates but no VerifiedChains
		tlsState := &tls.ConnectionState{
			PeerCertificates: []*x509.Certificate{
				makeCert("device-1", "TeslaMotors"),
			},
			VerifiedChains: nil,
		}
		srv := httptest.NewServer(withTLSState(http.HandlerFunc(s.ServeBinaryWs(conf)), tlsState))
		defer srv.Close()
		u, _ := url.Parse(srv.URL)
		u.Scheme = "ws"

		dialer := &websocket.Dialer{HandshakeTimeout: 1 * time.Second}
		conn, _, err := dialer.Dial(u.String(), nil)
		Expect(err).NotTo(HaveOccurred())

		// Server should close the connection due to empty VerifiedChains
		err = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
		Expect(err).NotTo(HaveOccurred())
		_, _, err = conn.ReadMessage()
		Expect(err).To(HaveOccurred())
		_ = conn.Close()
	})

	It("ServeBinaryWs uses verified leaf cert, not last PeerCertificate", func() {
		logger, _ := logrus.NoOpLogger()

		spy := &spyProducer{captured: make(chan *telemetry.Record, 1)}

		conf := &config.Config{
			RateLimit: &config.RateLimit{
				MessageLimit:              1,
				MessageIntervalTimeSecond: 1 * time.Second,
			},
			MetricCollector: testMetrics,
		}

		registry := streaming.NewSocketRegistry()
		producerRules = map[string][]telemetry.Producer{"V": {spy}}
		_, s, err := streaming.InitServer(conf, airbrake.NewAirbrakeHandler(nil), producerRules, logger, registry)
		Expect(err).NotTo(HaveOccurred())

		realCert := makeCert("device-1", "TeslaMotors")
		spoofedCert := makeCert("SPOOFED-VIN", "TeslaMotors")

		tlsState := &tls.ConnectionState{
			PeerCertificates: []*x509.Certificate{realCert, spoofedCert},
			VerifiedChains:   [][]*x509.Certificate{{realCert}},
		}
		srv := httptest.NewServer(withTLSState(http.HandlerFunc(s.ServeBinaryWs(conf)), tlsState))
		defer srv.Close()
		u, _ := url.Parse(srv.URL)
		u.Scheme = "ws"

		dialer := &websocket.Dialer{HandshakeTimeout: 1 * time.Second}
		conn, _, err := dialer.Dial(u.String(), nil)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = conn.Close() }()

		streamMsg := messages.StreamMessage{
			TXID:         []byte("test-txid"),
			SenderID:     []byte("vehicle_device.blah"),
			DeviceID:     []byte("blah"),
			DeviceType:   []byte("vehicle_device"),
			MessageTopic: []byte("V"),
			Payload:      []byte{},
		}
		msgBytes, err := streamMsg.ToBytes()
		Expect(err).NotTo(HaveOccurred())

		err = conn.WriteMessage(websocket.BinaryMessage, msgBytes)
		Expect(err).NotTo(HaveOccurred())

		// The record VIN must come from the verified cert ("device-1")
		var record *telemetry.Record
		Eventually(spy.captured).Should(Receive(&record))
		Expect(record.Vin).To(Equal("device-1"))
	})
})
