package streaming_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/messages"
	"github.com/teslamotors/fleet-telemetry/protos"
	"github.com/teslamotors/fleet-telemetry/server/streaming"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

var _ = Describe("Records with no dispatcher", func() {
	It("logs an error instead of counting them as dispatched", func() {
		logger, hook := logrus.NoOpLogger()
		conf := CreateTestConfig()
		identity := &telemetry.RequestIdentity{DeviceID: "42", SenderID: "vehicle_device.42"}
		// The server is configured for V only, as a real deployment can be.
		serializer := telemetry.NewBinarySerializer(identity, map[string][]telemetry.Producer{"V": {}}, logger)
		socketManager := streaming.NewSocketManager(nil, identity, nil, conf, logger)

		payload, err := proto.Marshal(&protos.VehicleAlerts{
			Vin:       "42",
			CreatedAt: timestamppb.Now(),
			Alerts:    []*protos.VehicleAlert{{Name: "test_alert"}},
		})
		Expect(err).NotTo(HaveOccurred())

		msg := messages.StreamMessage{TXID: []byte("1"), MessageTopic: []byte("alerts"), Payload: payload}
		msg.SetIdentity("vehicle_device", "42")
		raw, err := msg.ToBytes()
		Expect(err).NotTo(HaveOccurred())

		socketManager.ParseAndProcessRecord(serializer, raw)

		var messages []string
		for _, entry := range hook.AllEntries() {
			messages = append(messages, entry.Message)
		}
		Expect(messages).To(ContainElement("no_dispatcher_configured"))
	})
})
