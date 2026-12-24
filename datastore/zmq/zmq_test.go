package zmq

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pebbe/zmq4"

	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/metrics"
	"github.com/teslamotors/fleet-telemetry/server/airbrake"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

func newTestProducer(t *testing.T, addr string, ackChan chan *telemetry.Record) *Producer {
	t.Helper()
	log, _ := logrus.NoOpLogger()
	collector := metrics.NewCollector(nil, log)
	producer, err := NewProducer(context.Background(), &Config{Addr: addr}, collector, "test",
		airbrake.NewAirbrakeHandler(nil), ackChan, map[string]interface{}{"V": true}, log)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	return producer.(*Producer)
}

func TestNoAckWithoutSubscriber(t *testing.T) {
	ackChan := make(chan *telemetry.Record, 1)
	producer := newTestProducer(t, "tcp://127.0.0.1:0", ackChan)
	defer producer.Close()

	producer.Produce(&telemetry.Record{Vin: "5YJ3E1EA7KF000001", TxType: "V", PayloadBytes: []byte("payload")})

	select {
	case <-ackChan:
		t.Fatal("record was acked as delivered although no subscriber was connected")
	case <-time.After(500 * time.Millisecond):
	}
}

func TestAckWithSubscriber(t *testing.T) {
	ackChan := make(chan *telemetry.Record, 1)
	producer := newTestProducer(t, "tcp://127.0.0.1:0", ackChan)
	defer producer.Close()

	subscriber, err := zmq4.NewSocket(zmq4.SUB)
	if err != nil {
		t.Fatalf("subscriber socket: %v", err)
	}
	defer subscriber.Close()
	if err := subscriber.SetSubscribe(""); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	endpoint, err := producer.sock.GetLastEndpoint()
	if err != nil {
		t.Fatalf("last endpoint: %v", err)
	}
	if err := subscriber.Connect(endpoint); err != nil {
		t.Fatalf("connect: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&producer.peers) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(&producer.peers) == 0 {
		t.Fatal("monitor never saw the subscriber connect")
	}

	producer.Produce(&telemetry.Record{Vin: "5YJ3E1EA7KF000001", TxType: "V", PayloadBytes: []byte("payload")})

	select {
	case <-ackChan:
	case <-time.After(2 * time.Second):
		t.Fatal("record was not acked although a subscriber was connected")
	}

	subscriber.SetRcvtimeo(2 * time.Second)
	topic, err := subscriber.Recv(0)
	if err != nil {
		t.Fatalf("subscriber did not receive the record: %v", err)
	}
	if topic != "test_V" {
		t.Fatalf("subscriber got topic %q, want %q", topic, "test_V")
	}
}
