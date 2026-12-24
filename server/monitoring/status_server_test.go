package monitoring

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"google.golang.org/protobuf/proto"

	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/messages"
	"github.com/teslamotors/fleet-telemetry/protos"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

// sendAlertsRecord flows a realistic `alerts` stream message through
// telemetry.NewRecord so the camera visibility tracker is updated exactly as
// it would be when a vehicle streams an alert.
func sendAlertsRecord(t *testing.T, serializer *telemetry.BinarySerializer, vin string, alerts ...*protos.VehicleAlert) {
	t.Helper()

	payload, err := proto.Marshal(&protos.VehicleAlerts{Vin: vin, Alerts: alerts})
	if err != nil {
		t.Fatalf("marshal alerts: %v", err)
	}

	message := messages.StreamMessage{
		TXID:         []byte("tx-1"),
		SenderID:     []byte("vehicle_device.42"),
		MessageTopic: []byte("alerts"),
		Payload:      payload,
	}
	recordMsg, err := message.ToBytes()
	if err != nil {
		t.Fatalf("build stream message: %v", err)
	}

	if _, err := telemetry.NewRecord(serializer, recordMsg, "socket-1", false); err != nil {
		t.Fatalf("new record: %v", err)
	}
}

func TestCameraVisibilityEndpoint(t *testing.T) {
	logger, _ := logrus.NoOpLogger()
	telemetry.ResetCameraVisibility()

	serializer := telemetry.NewBinarySerializer(
		&telemetry.RequestIdentity{DeviceID: "5YJSA1E26MF", SenderID: "vehicle_device.5YJSA1E26MF"},
		map[string][]telemetry.Producer{"alerts": nil},
		logger,
	)

	s := &statusServer{logger: logger}

	// Unknown VIN -> 404 with a JSON error.
	rec := httptest.NewRecorder()
	s.CameraVisibility(rec, httptest.NewRequest("GET", "/camera_status?vin=UNKNOWN", nil))
	if rec.Code != 404 {
		t.Fatalf("expected 404 for unknown vin, got %d", rec.Code)
	}

	// No vehicle seen yet -> empty object.
	rec = httptest.NewRecorder()
	s.CameraVisibility(rec, httptest.NewRequest("GET", "/camera_status", nil))
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var all map[string]telemetry.CameraVisibility
	if err := json.Unmarshal(rec.Body.Bytes(), &all); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(all) != 0 {
		t.Fatalf("expected empty map, got %v", all)
	}

	// A camera obstruction alert streamed while parked.
	sendAlertsRecord(t, serializer, "5YJSA1E26MF",
		&protos.VehicleAlert{Name: "APP_w463_selfDrivingCamObstrcted"},
	)

	rec = httptest.NewRecorder()
	s.CameraVisibility(rec, httptest.NewRequest("GET", "/camera_status?vin=5YJSA1E26MF", nil))
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected application/json, got %q", ct)
	}

	var status telemetry.CameraVisibility
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if !status.Obstructed || status.Status != "obstructed" {
		t.Fatalf("expected obstructed status, got %+v", status)
	}
	if status.Vin != "5YJSA1E26MF" {
		t.Fatalf("expected vin in response, got %+v", status)
	}
	if len(status.Alerts) != 1 || status.Alerts[0].Camera != "self_driving" {
		t.Fatalf("expected one self_driving alert, got %+v", status.Alerts)
	}
	if status.UpdatedAt == 0 {
		t.Fatalf("expected updated_at to be set, got %+v", status)
	}

	// The full list contains the vehicle.
	rec = httptest.NewRecorder()
	s.CameraVisibility(rec, httptest.NewRequest("GET", "/camera_status", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &all); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if _, ok := all["5YJSA1E26MF"]; !ok {
		t.Fatalf("expected vehicle in full list, got %v", all)
	}

	// Method other than GET/HEAD is rejected.
	rec = httptest.NewRecorder()
	s.CameraVisibility(rec, httptest.NewRequest("POST", "/camera_status", nil))
	if rec.Code != 405 {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}
