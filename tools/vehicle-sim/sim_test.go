package main

import (
	"testing"

	"google.golang.org/protobuf/proto"

	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/messages"
	"github.com/teslamotors/fleet-telemetry/protos"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

const testVIN = "5YJ3E1EA7KF000001"

// TestPayloadsDeserialize is the check that matters for a simulator: what it
// builds has to survive the server's own decoder and come out with the right
// topic, VIN and fields. It runs without a server, a broker or a certificate.
func TestPayloadsDeserialize(t *testing.T) {
	logger, _ := logrus.NoOpLogger()
	identity := &telemetry.RequestIdentity{
		DeviceID: testVIN,
		SenderID: "vehicle_device." + testVIN,
	}
	serializer := telemetry.NewBinarySerializer(
		identity,
		map[string][]telemetry.Producer{"V": {}, "alerts": {}, "errors": {}},
		logger,
	)

	for _, topic := range []string{"V", "alerts", "errors"} {
		t.Run(topic, func(t *testing.T) {
			payload, err := BuildPayload(topic, testVIN, 1)
			if err != nil {
				t.Fatalf("BuildPayload: %v", err)
			}

			msg := messages.StreamMessage{
				TXID:         []byte("1"),
				MessageTopic: []byte(topic),
				Payload:      payload,
			}
			msg.SetIdentity("vehicle_device", testVIN)
			raw, err := msg.ToBytes()
			if err != nil {
				t.Fatalf("encode: %v", err)
			}

			record, err := telemetry.NewRecord(serializer, raw, "socket-1", false)
			if err != nil {
				t.Fatalf("server decode: %v", err)
			}
			if record.TxType != topic {
				t.Errorf("topic: got %q want %q", record.TxType, topic)
			}
			if record.Vin != testVIN {
				t.Errorf("vin: got %q want %q", record.Vin, testVIN)
			}
			if len(record.PayloadBytes) == 0 {
				t.Fatal("empty payload after decode")
			}

			switch topic {
			case "V":
				var data protos.Payload
				if err := proto.Unmarshal(record.PayloadBytes, &data); err != nil {
					t.Fatalf("unmarshal vehicle data: %v", err)
				}
				if data.Vin != testVIN {
					t.Errorf("payload vin: got %q want %q", data.Vin, testVIN)
				}
				if len(data.Data) == 0 {
					t.Error("no data points")
				}
			case "alerts":
				var alerts protos.VehicleAlerts
				if err := proto.Unmarshal(record.PayloadBytes, &alerts); err != nil {
					t.Fatalf("unmarshal alerts: %v", err)
				}
				if len(alerts.Alerts) != 1 {
					t.Errorf("alerts: got %d want 1", len(alerts.Alerts))
				}
			case "errors":
				var errs protos.VehicleErrors
				if err := proto.Unmarshal(record.PayloadBytes, &errs); err != nil {
					t.Fatalf("unmarshal errors: %v", err)
				}
				if len(errs.Errors) != 1 {
					t.Errorf("errors: got %d want 1", len(errs.Errors))
				}
			}
		})
	}
}

func TestUnknownTopicIsRejected(t *testing.T) {
	if _, err := BuildPayload("connectivity", testVIN, 1); err == nil {
		t.Fatal("expected an error for an unsupported topic")
	}
}
