package kafka_test

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestMain fails the package when a producer goroutine outlives the tests, which
// is the leak #583 describes: NewProducer starts handleProducerEvents and
// reportProducerMetrics, and Close has to stop both.
//
// This is the standard-library equivalent of goleak.VerifyTestMain. The
// repository does not depend on goleak, and a leak detector that only reports
// after the process exits is worth the forty lines here.
func TestMain(m *testing.M) {
	code := m.Run()
	if leaked := leakedProducerGoroutines(); len(leaked) > 0 {
		os.Stderr.WriteString("goroutines still running after the tests:\n\n" + strings.Join(leaked, "\n\n") + "\n")
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// leakedProducerGoroutines gives the goroutines a moment to finish, because a
// goroutine that is told to stop does not stop before the next instruction runs.
func leakedProducerGoroutines() []string {
	deadline := time.Now().Add(2 * time.Second)
	for {
		leaked := producerGoroutines()
		if len(leaked) == 0 || time.Now().After(deadline) {
			return leaked
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func producerGoroutines() []string {
	buf := make([]byte, 1<<16)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}

	var leaked []string
	for _, goroutine := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(goroutine, "fleet-telemetry/datastore/kafka.(*Producer)") {
			leaked = append(leaked, goroutine)
		}
	}
	return leaked
}
