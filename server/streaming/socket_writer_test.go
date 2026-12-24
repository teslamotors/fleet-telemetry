package streaming

import (
	"testing"
	"time"

	logrus "github.com/teslamotors/fleet-telemetry/logger"
)

func testSocketManager(t *testing.T) *SocketManager {
	t.Helper()
	log, _ := logrus.NoOpLogger()
	return &SocketManager{
		writeChan:  make(chan SocketMessage, 4),
		writerDone: make(chan struct{}),
		logger:     log,
	}
}

func TestSendToWriterDeliversWhileWriterRuns(t *testing.T) {
	sm := testSocketManager(t)
	if !sm.sendToWriter(SocketMessage{MsgType: 2, Txid: "1", Msg: []byte("ack")}) {
		t.Fatal("sendToWriter reported a closed writer while the writer is running")
	}
	if got := len(sm.writeChan); got != 1 {
		t.Fatalf("writeChan has %d messages, want 1", got)
	}
}

// The writer stops when a write fails. After that nothing drains writeChan, so a
// blocking send would hang once the buffer fills.
func TestSendToWriterDoesNotBlockAfterWriterStops(t *testing.T) {
	sm := testSocketManager(t)
	for i := 0; i < cap(sm.writeChan); i++ {
		sm.writeChan <- SocketMessage{}
	}
	close(sm.writerDone)

	done := make(chan bool, 1)
	go func() {
		done <- sm.sendToWriter(SocketMessage{MsgType: 2, Txid: "1", Msg: []byte("ack")})
	}()

	select {
	case sent := <-done:
		if sent {
			t.Fatal("sendToWriter reported success with a stopped writer and a full buffer")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sendToWriter blocked with a stopped writer")
	}
}
