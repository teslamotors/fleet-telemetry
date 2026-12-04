package streaming

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/messages"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

const resyncTopic = "resync"

// ResyncRequest is the JSON body for POST /resync.
// An empty Fields list means "all configured fields" (vehicle interprets).
type ResyncRequest struct {
	VIN    string   `json:"vin"`
	Fields []string `json:"fields,omitempty"`
}

// ResyncResponse is returned by POST /resync.
// State is the merged last value of each requested field, which is available
// even when the vehicle is offline. Seq increases once per merged payload.
type ResyncResponse struct {
	VIN             string                     `json:"vin"`
	SocketsNotified int                        `json:"sockets_notified"`
	Fields          []string                   `json:"fields,omitempty"`
	Seq             uint64                     `json:"seq,omitempty"`
	State           map[string]json.RawMessage `json:"state,omitempty"`
	UpdatedAt       string                     `json:"updated_at,omitempty"`
	FirmwareRefresh string                     `json:"firmware_refresh"`
}

// HandleResync requests that a connected vehicle resend telemetry fields.
// This is the application-controlled true-up path discussed in #246: after a
// backend outage, the app asks fleet-telemetry to forward a resync request on
// the vehicle's open WebSocket(s).
func (s *Server) HandleResync() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var req ResyncRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			http.Error(w, fmt.Sprintf("invalid json: %v", err), http.StatusBadRequest)
			return
		}
		if req.VIN == "" {
			http.Error(w, "vin is required", http.StatusBadRequest)
			return
		}

		notified, err := s.RequestVehicleResync(req.VIN, req.Fields)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		resp := ResyncResponse{
			VIN:             req.VIN,
			SocketsNotified: notified,
			Fields:          req.Fields,
			FirmwareRefresh: "offline",
		}
		if notified > 0 {
			resp.FirmwareRefresh = "sent"
		}
		if s.state != nil {
			if state, ok := s.state.Get(req.VIN); ok {
				state = filterVehicleState(state, req.Fields)
				resp.Seq = state.Seq
				resp.State = state.Fields
				if !state.UpdatedAt.IsZero() {
					resp.UpdatedAt = state.UpdatedAt.Format(time.RFC3339Nano)
				}
			}
		}
		if notified == 0 && len(resp.State) == 0 {
			http.Error(w, fmt.Sprintf("no stored state and no active websocket for vin %s", req.VIN), http.StatusConflict)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}
}

// HandleState returns the merged field snapshot for a VIN.
func (s *Server) HandleState() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		vin := r.URL.Query().Get("vin")
		if vin == "" {
			http.Error(w, "vin is required", http.StatusBadRequest)
			return
		}
		if s.state == nil {
			http.Error(w, "state store is not configured", http.StatusNotFound)
			return
		}
		state, ok := s.state.Get(vin)
		if !ok {
			http.Error(w, "no state for vin", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(state)
	}
}

// ObserveTelemetry merges one vehicle payload into the field snapshot.
func (s *Server) ObserveTelemetry(record *telemetry.Record) {
	if s.state != nil {
		s.state.Observe(record)
	}
}

// RequestVehicleResync sends a resync control message on every active socket for vin.
// Returns the number of sockets notified. Zero is not an error: the caller still
// receives the stored field snapshot when the vehicle is offline.
func (s *Server) RequestVehicleResync(vin string, fields []string) (int, error) {
	sockets := s.registry.GetSocketsForDevice(vin)
	if len(sockets) == 0 {
		return 0, nil
	}

	payload, err := buildResyncMessage(vin, fields)
	if err != nil {
		return 0, err
	}

	for _, socket := range sockets {
		socket.Send(websocket.BinaryMessage, payload)
	}

	s.logger.ActivityLog("vehicle_resync_requested", logrus.LogInfo{
		"deviceID":         vin,
		"sockets_notified": len(sockets),
		"fields":           fields,
	})
	return len(sockets), nil
}

func buildResyncMessage(vin string, fields []string) ([]byte, error) {
	if fields == nil {
		fields = []string{}
	}
	body, err := json.Marshal(map[string]interface{}{
		"fields": fields,
	})
	if err != nil {
		return nil, err
	}

	msg := messages.StreamMessage{
		TXID:         []byte(uuid.New().String()),
		SenderID:     []byte("fleet-telemetry"),
		DeviceID:     []byte(vin),
		DeviceType:   []byte("vehicle_device"),
		MessageTopic: []byte(resyncTopic),
		Payload:      body,
		CreatedAt:    uint32(time.Now().Unix()),
	}
	return msg.ToBytes()
}
