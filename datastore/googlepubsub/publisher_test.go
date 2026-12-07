package googlepubsub_test

import (
	"context"
	"os"
	"sync"
	"sync/atomic"

	"cloud.google.com/go/pubsub/apiv1/pubsubpb"
	"cloud.google.com/go/pubsub/pstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/teslamotors/fleet-telemetry/datastore/googlepubsub"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/metrics"
	"github.com/teslamotors/fleet-telemetry/server/airbrake"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

// publishReactor counts the Publish RPCs the fake server receives, and holds
// each one until release is closed.
type publishReactor struct {
	n       atomic.Int64
	release chan struct{}
}

func (r *publishReactor) React(_ interface{}) (bool, interface{}, error) {
	r.n.Add(1)
	<-r.release
	return false, nil, nil
}

var _ = Describe("GooglePubsubProducer", func() {
	var (
		server   *pstest.Server
		reactor  *publishReactor
		producer *googlepubsub.Producer
		acks     chan *telemetry.Record
	)

	BeforeEach(func() {
		// NewProducer refuses to use the emulator when credentials are also set
		if creds, ok := os.LookupEnv("GOOGLE_APPLICATION_CREDENTIALS"); ok {
			Expect(os.Unsetenv("GOOGLE_APPLICATION_CREDENTIALS")).To(Succeed())
			DeferCleanup(os.Setenv, "GOOGLE_APPLICATION_CREDENTIALS", creds)
		}

		reactor = &publishReactor{release: make(chan struct{})}
		close(reactor.release)
		server = pstest.NewServer(pstest.ServerReactorOption{FuncName: "Publish", Reactor: reactor})
		if prev, ok := os.LookupEnv("PUBSUB_EMULATOR_HOST"); ok {
			DeferCleanup(os.Setenv, "PUBSUB_EMULATOR_HOST", prev)
		} else {
			DeferCleanup(os.Unsetenv, "PUBSUB_EMULATOR_HOST")
		}
		Expect(os.Setenv("PUBSUB_EMULATOR_HOST", server.Addr)).To(Succeed())

		logger, _ := logrus.NoOpLogger()
		acks = make(chan *telemetry.Record, 1000)
		p, err := googlepubsub.NewProducer(false, "test-project", "ns", metrics.NewCollector(nil, logger),
			airbrake.NewAirbrakeHandler(nil), acks, map[string]interface{}{"V": true}, logger)
		Expect(err).NotTo(HaveOccurred())
		producer = p.(*googlepubsub.Producer)
		Expect(producer.ProvisionTopics([]string{"V"})).To(Succeed())
		// "alerts" exists but isn't provisioned, so Produce creates its Topic on first use
		_, err = server.GServer.CreateTopic(context.Background(), &pubsubpb.Topic{Name: "projects/test-project/topics/ns_alerts"})
		Expect(err).NotTo(HaveOccurred())
	})

	AfterEach(func() {
		// Let a publish a failed test left waiting go through, or closing hangs
		if reactor != nil {
			select {
			case <-reactor.release:
			default:
				close(reactor.release)
			}
		}
		if producer != nil {
			// Also covers a second Close in the specs that already closed it
			Expect(producer.Close()).To(Succeed())
		}
		if server != nil {
			_ = server.Close()
		}
	})

	It("batches concurrent records into shared publish requests", func() {
		const records = 200
		var wg sync.WaitGroup
		for i := 0; i < records; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				producer.Produce(record([]string{"V", "alerts"}[i%2]))
			}()
		}
		wg.Wait()

		messages := server.Messages()
		Expect(messages).To(HaveLen(records))
		for _, m := range messages {
			Expect(m.Topic).To(Equal("projects/test-project/topics/ns_" + string(m.Data)))
			Expect(m.Attributes).To(HaveKeyWithValue("vin", "TEST123"))
			Expect(m.Attributes).To(HaveKeyWithValue("txtype", string(m.Data)))
		}
		Expect(reactor.n.Load()).To(BeNumerically("<", records/4))
	})

	It("waits for in-flight records when closed", func() {
		reactor.release = make(chan struct{})
		produced := make(chan struct{})
		go func() {
			defer close(produced)
			producer.Produce(record("V"))
		}()
		Eventually(reactor.n.Load, "5s").Should(BeNumerically("==", 1))

		closed := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(closed)
			Expect(producer.Close()).To(Succeed())
		}()
		Consistently(closed, "200ms").ShouldNot(BeClosed())
		close(reactor.release)
		Eventually(closed, "5s").Should(BeClosed())
		Eventually(produced, "5s").Should(BeClosed())
		Expect(acks).To(HaveLen(1))
		Expect(server.Messages()).To(HaveLen(1))
	})

	It("doesn't leave records produced during or after Close waiting for the publish timeout", func() {
		var wg sync.WaitGroup
		for i := 0; i < 50; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				producer.Produce(record([]string{"V", "alerts"}[i%2]))
			}()
		}
		Expect(producer.Close()).To(Succeed())
		inFlight := make(chan struct{})
		go func() {
			wg.Wait()
			close(inFlight)
		}()
		Eventually(inFlight, "5s").Should(BeClosed())
		published := len(server.Messages())

		// Publishing through the closed client would block for the 60 s publish
		// timeout before failing.
		done := make(chan struct{})
		go func() {
			defer close(done)
			producer.Produce(record("V"))
			producer.Produce(record("errors"))
		}()
		Eventually(done, "5s").Should(BeClosed())
		Expect(server.Messages()).To(HaveLen(published))
	})
})

func record(txType string) *telemetry.Record {
	return &telemetry.Record{TxType: txType, Vin: "TEST123", Txid: "txid", PayloadBytes: []byte(txType)}
}
