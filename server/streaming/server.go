package streaming

import (
	"context"
	"crypto/x509"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/teslamotors/fleet-telemetry/config"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/messages"
	"github.com/teslamotors/fleet-telemetry/metrics"
	"github.com/teslamotors/fleet-telemetry/metrics/adapter"
	"github.com/teslamotors/fleet-telemetry/protos"
	"github.com/teslamotors/fleet-telemetry/server/airbrake"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

var (
	upgrader = websocket.Upgrader{
		// disable origin checking on the websocket.  we're not serving browsers
		CheckOrigin:     func(_ *http.Request) bool { return true },
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
	}

	serverMetricsRegistry ServerMetrics
	serverMetricsOnce     sync.Once
)

const (
	connectitivityTopic = "connectivity"
)

// ServerMetrics stores metrics reported from this package
type ServerMetrics struct {
	reliableAckCount     adapter.Counter
	reliableAckMissCount adapter.Counter
}

// Server stores server resources
type Server struct {
	// DispatchRules is a mapping of topics (records type) to their dispatching methods (loaded from Records json)
	DispatchRules map[string][]telemetry.Producer

	logger *logrus.Logger
	// Metrics collects metrics for the application
	metricsCollector metrics.MetricCollector

	airbrakeHandler *airbrake.Handler

	registry *SocketRegistry

	ackChan chan (*telemetry.Record)

	reliableAckSources map[string]telemetry.Dispatcher

	// disconnectGrace delays VIN-level DISCONNECTED so a reconnect gap is not a flap.
	disconnectGrace   time.Duration
	pendingMu         sync.Mutex
	pendingDisconnect map[string]*pendingVINDisconnect
}

type pendingVINDisconnect struct {
	cancel     context.CancelFunc
	socket     *SocketManager
	serializer *telemetry.BinarySerializer
}

// InitServer initializes the main server
func InitServer(c *config.Config, airbrakeHandler *airbrake.Handler, producerRules map[string][]telemetry.Producer, logger *logrus.Logger, registry *SocketRegistry) (*http.Server, *Server, error) {

	socketServer := &Server{
		DispatchRules:      producerRules,
		metricsCollector:   c.MetricCollector,
		logger:             logger,
		airbrakeHandler:    airbrakeHandler,
		registry:           registry,
		ackChan:            c.AckChan,
		reliableAckSources: c.ReliableAckSources,
		disconnectGrace:    connectivityGrace(c),
		pendingDisconnect:  make(map[string]*pendingVINDisconnect),
	}
	registerServerMetricsOnce(socketServer.metricsCollector)

	mux := http.NewServeMux()
	mux.HandleFunc("/", socketServer.ServeBinaryWs(c))
	mux.Handle("/status", socketServer.airbrakeHandler.WithReporting(http.HandlerFunc(socketServer.Status())))

	server := &http.Server{Addr: fmt.Sprintf("%v:%v", c.Host, c.Port), Handler: serveHTTPWithLogs(mux, logger)}
	go socketServer.handleAcks()
	return server, socketServer, nil
}

func (s *Server) handleAcks() {
	for record := range s.ackChan {
		reliableAckSource := string(s.reliableAckSources[record.TxType])
		if record.Serializer != nil {
			if socket := s.registry.GetSocket(record.SocketID); socket != nil {
				serverMetricsRegistry.reliableAckCount.Inc(map[string]string{"record_type": record.TxType, "dispatcher": reliableAckSource})
				socket.respondToVehicle(record, nil)
			} else {
				serverMetricsRegistry.reliableAckMissCount.Inc(map[string]string{"record_type": record.TxType, "dispatcher": reliableAckSource})
			}
		}
	}
}

// serveHTTPWithLogs wraps a handler and logs the request
func serveHTTPWithLogs(h http.Handler, logger *logrus.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		urlPath := r.URL.Path
		start := time.Now()
		uuidStr := uuid.New().String()

		requestLogInfo := logrus.LogInfo{"uuid": uuidStr, "method": r.Method, "urlPath": urlPath, "remote_ip": r.RemoteAddr}
		logger.ActivityLog("request_start", requestLogInfo)

		h.ServeHTTP(w, r)

		requestLogInfo["duration_ms"] = int(time.Since(start).Milliseconds())
		logger.ActivityLog("request_end", requestLogInfo)
	})
}

// Status API shows server with mtls config is up
func (s *Server) Status() func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "mtls ok")
	}
}

// ServeBinaryWs serves a http query and upgrades it to a websocket -- only serves binary data coming from the ws
func (s *Server) ServeBinaryWs(config *config.Config) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if ws := s.promoteToWebsocket(w, r); ws != nil {
			ctx := context.WithValue(context.Background(), SocketContext, map[string]interface{}{"request": r})
			requestIdentity, err := extractIdentityFromConnection(r)
			if err != nil {
				s.logger.ErrorLog("extract_sender_id_err", err, nil)
				_ = ws.Close()
				return
			}

			binarySerializer := telemetry.NewBinarySerializer(requestIdentity, s.DispatchRules, s.logger)
			socketManager := NewSocketManager(ctx, requestIdentity, ws, config, s.logger)
			s.registerSocket(socketManager, binarySerializer)
			defer s.deregisterSocket(socketManager, binarySerializer)

			socketManager.ProcessTelemetry(binarySerializer)
		}
	}
}

func (s *Server) dispatchConnectivityEvent(sm *SocketManager, serializer *telemetry.BinarySerializer, event protos.ConnectivityEvent) error {
	connectivityDispatcher, ok := s.DispatchRules[connectitivityTopic]
	if !ok {
		return nil
	}

	connectivityMessage := &protos.VehicleConnectivity{
		Vin:              sm.requestIdentity.DeviceID,
		ConnectionId:     sm.UUID,
		NetworkInterface: sm.GetNetworkInterface(),
		CreatedAt:        timestamppb.Now(),
		Status:           event,
	}

	payload, err := proto.Marshal(connectivityMessage)
	if err != nil {
		return err
	}

	// creating streamMessage is hack to satisfy input reqirements for telemetry.NewRecord
	streamMessage := messages.StreamMessage{
		TXID:         []byte(sm.UUID),
		SenderID:     []byte(sm.requestIdentity.SenderID),
		DeviceID:     []byte(sm.requestIdentity.DeviceID),
		DeviceType:   []byte("vehicle_device"),
		MessageTopic: []byte(connectitivityTopic),
		Payload:      payload,
		CreatedAt:    uint32(connectivityMessage.CreatedAt.AsTime().Unix()),
	}

	message, err := streamMessage.ToBytes()
	if err != nil {
		return err
	}
	record, err := telemetry.NewRecord(serializer, message, sm.UUID, sm.transmitDecodedRecords)
	if err != nil {
		return err
	}
	for _, dispatcher := range connectivityDispatcher {
		dispatcher.Produce(record)
	}
	return nil
}

func connectivityGrace(c *config.Config) time.Duration {
	if c == nil || c.ConnectivityDisconnectGraceSeconds == nil {
		return 15 * time.Second
	}
	return time.Duration(*c.ConnectivityDisconnectGraceSeconds) * time.Second
}

func (s *Server) registerSocket(sm *SocketManager, serializer *telemetry.BinarySerializer) {
	// A socket that arrives while DISCONNECTED is being held open continues the
	// same VIN session. That covers wifi/cellular overlap and a reconnect that
	// does not overlap the previous socket.
	continued := s.cancelPendingDisconnect(sm.requestIdentity.DeviceID)
	if !s.registry.RegisterSocket(sm) || continued {
		return
	}
	event := protos.ConnectivityEvent_CONNECTED
	if err := s.dispatchConnectivityEvent(sm, serializer, event); err != nil {
		s.logger.ErrorLog("connectivity_registeration_error", err, logrus.LogInfo{"deviceID": sm.requestIdentity.DeviceID, "event": event})
	}
}

func (s *Server) deregisterSocket(sm *SocketManager, serializer *telemetry.BinarySerializer) {
	// Only the last socket for a VIN can end the session. The event itself waits
	// out disconnectGrace so a short reconnect is not published as offline (#244).
	if !s.registry.DeregisterSocket(sm) {
		return
	}
	s.scheduleDisconnect(sm, serializer)
}

func (s *Server) scheduleDisconnect(sm *SocketManager, serializer *telemetry.BinarySerializer) {
	if s.disconnectGrace <= 0 {
		s.emitDisconnect(sm, serializer)
		return
	}
	deviceID := sm.requestIdentity.DeviceID
	ctx, cancel := context.WithCancel(context.Background())
	s.pendingMu.Lock()
	if previous, ok := s.pendingDisconnect[deviceID]; ok {
		previous.cancel()
	}
	s.pendingDisconnect[deviceID] = &pendingVINDisconnect{cancel: cancel, socket: sm, serializer: serializer}
	s.pendingMu.Unlock()

	go func() {
		timer := time.NewTimer(s.disconnectGrace)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		s.pendingMu.Lock()
		current, ok := s.pendingDisconnect[deviceID]
		if !ok || current.socket != sm {
			s.pendingMu.Unlock()
			return
		}
		delete(s.pendingDisconnect, deviceID)
		s.pendingMu.Unlock()
		s.emitDisconnect(sm, serializer)
	}()
}

func (s *Server) cancelPendingDisconnect(deviceID string) bool {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	pending, ok := s.pendingDisconnect[deviceID]
	if !ok {
		return false
	}
	delete(s.pendingDisconnect, deviceID)
	pending.cancel()
	return true
}

func (s *Server) emitDisconnect(sm *SocketManager, serializer *telemetry.BinarySerializer) {
	event := protos.ConnectivityEvent_DISCONNECTED
	if err := s.dispatchConnectivityEvent(sm, serializer, event); err != nil {
		s.logger.ErrorLog("connectivity_deregisteration_error", err, logrus.LogInfo{"deviceID": sm.requestIdentity.DeviceID, "event": event})
	}
}

func (s *Server) promoteToWebsocket(w http.ResponseWriter, r *http.Request) *websocket.Conn {
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.airbrakeHandler.ReportError(r, err)
		if _, ok := err.(websocket.HandshakeError); !ok {
			s.logger.ErrorLog("websocket_promotion_error", err, nil)
		}
		return nil
	}

	return ws
}

func extractIdentityFromConnection(r *http.Request) (*telemetry.RequestIdentity, error) {
	cert, err := extractCertFromHeaders(r)
	if err != nil {
		return nil, err
	}

	clientType, deviceID, err := messages.CreateIdentityFromCert(cert)
	if err != nil {
		return nil, fmt.Errorf("create_identity issuer: %s, common_name: %s, err: %v", cert.Issuer.CommonName, cert.Subject.CommonName, err)
	}
	return &telemetry.RequestIdentity{
		DeviceID:            deviceID,
		SenderID:            clientType + "." + deviceID,
		DeviceClientVersion: r.Header.Get("Version"),
	}, nil
}

func extractCertFromHeaders(r *http.Request) (*x509.Certificate, error) {
	if r.TLS == nil {
		return nil, fmt.Errorf("missing_tls_state")
	}
	if len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		return nil, fmt.Errorf("missing_verified_client_certificate")
	}
	return r.TLS.VerifiedChains[0][0], nil
}

func registerServerMetricsOnce(metricsCollector metrics.MetricCollector) {
	serverMetricsOnce.Do(func() { registerServerMetrics(metricsCollector) })
}

func registerServerMetrics(metricsCollector metrics.MetricCollector) {

	serverMetricsRegistry.reliableAckCount = metricsCollector.RegisterCounter(adapter.CollectorOptions{
		Name:   "reliable_ack",
		Help:   "The number of reliable acknowledgements.",
		Labels: []string{"record_type", "dispatcher"},
	})

	serverMetricsRegistry.reliableAckMissCount = metricsCollector.RegisterCounter(adapter.CollectorOptions{
		Name:   "reliable_ack_miss",
		Help:   "The number of missing reliable acknowledgements.",
		Labels: []string{"record_type", "dispatcher"},
	})
}
