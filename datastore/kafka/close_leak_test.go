package kafka_test

import (
	"runtime"
	"testing"
	"time"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"

	kafkaproducer "github.com/teslamotors/fleet-telemetry/datastore/kafka"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/metrics"
	"github.com/teslamotors/fleet-telemetry/server/airbrake"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

// waitForGoroutines polls until the goroutine count drops to at most want, or the
// deadline passes. Goroutine scheduling is not instant, so a fixed sleep would be
// flaky in both directions.
func waitForGoroutines(want int, timeout time.Duration) int {
	deadline := time.Now().Add(timeout)
	got := runtime.NumGoroutine()
	for time.Now().Before(deadline) {
		got = runtime.NumGoroutine()
		if got <= want {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	return got
}

// TestCloseStopsProducerGoroutines covers #583: Close() must stop the two
// goroutines NewProducer starts, so a producer that is created and closed does
// not leak them. The broker address is unreachable on purpose; no broker is
// needed to observe the goroutines.
func TestCloseStopsProducerGoroutines(t *testing.T) {
	logger, _ := logrus.NoOpLogger()
	collector := metrics.NewCollector(nil, logger)
	airbrakeHandler := airbrake.NewAirbrakeHandler(nil)
	ackChan := make(chan *telemetry.Record, 10)

	before := runtime.NumGoroutine()

	cfg := &kafka.ConfigMap{"bootstrap.servers": "127.0.0.1:1"}
	producer, err := kafkaproducer.NewProducer(cfg, "testns", false, collector, airbrakeHandler, ackChan, map[string]interface{}{}, logger)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}

	// Give both goroutines time to start.
	if during := waitForGoroutines(before+2, 3*time.Second); during < before+2 {
		t.Logf("note: only %d goroutines during run (before=%d)", during, before)
	}

	if err := producer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if after := waitForGoroutines(before, 5*time.Second); after > before {
		t.Fatalf("goroutines leaked after Close: before=%d after=%d", before, after)
	}
}
