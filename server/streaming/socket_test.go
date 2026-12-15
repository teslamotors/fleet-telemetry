package streaming_test

import (
	"context"
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/sirupsen/logrus/hooks/test"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/teslamotors/fleet-telemetry/config"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/messages"
	"github.com/teslamotors/fleet-telemetry/messages/tesla"
	"github.com/teslamotors/fleet-telemetry/protos"
	"github.com/teslamotors/fleet-telemetry/server/streaming"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

var _ = Describe("Socket test", func() {
	var (
		conf            *config.Config
		logger          *logrus.Logger
		hook            *test.Hook
		serializer      *telemetry.BinarySerializer
		sm              *streaming.SocketManager
		requestIdentity *telemetry.RequestIdentity
	)

	BeforeEach(func() {
		conf = CreateTestConfig()
		logger, hook = logrus.NoOpLogger()
		requestIdentity = &telemetry.RequestIdentity{
			DeviceID: "42",
			SenderID: "vehicle_device.42",
		}
		serializer = telemetry.NewBinarySerializer(
			requestIdentity,
			map[string][]telemetry.Producer{"D4": nil},
			logger,
		)
		sm = streaming.NewSocketManager(context.Background(), requestIdentity, nil, conf, logger)
	})

	It("TestRecordsStatsToString", func() {
		logInfo := sm.RecordsStatsToLogInfo()
		Expect(logInfo["total"]).To(Equal("0"))

		sm.RecordsStats["test"] = 42
		logInfo = sm.RecordsStatsToLogInfo()

		Expect(logInfo["total"]).To(Equal("42"))
		Expect(logInfo["test"]).To(Equal("42"))
		Expect(hook.AllEntries()).To(BeEmpty())
	})

	It("TestStatsBytesPerRecords", func() {
		sm.ReportMetricBytesPerRecords("test", 42)
		Expect(sm.RecordsStats["test"]).To(Equal(42))

		sm.ReportMetricBytesPerRecords("test", 42)
		Expect(sm.RecordsStats["test"]).To(Equal(84))
	})

	var _ = Describe("ParseAndProcessMessage", func() {
		trackVIN := func(topic string) *spyProducer {
			conf.VinsSignalTrackingEnabled = []string{requestIdentity.DeviceID}
			sm = streaming.NewSocketManager(context.Background(), requestIdentity, nil, conf, logger)
			spy := &spyProducer{captured: make(chan *telemetry.Record, 1)}
			serializer.DispatchRules[topic] = []telemetry.Producer{spy}
			return spy
		}

		processMessage := func(msg messages.StreamMessage) []byte {
			GinkgoHelper()
			raw, err := msg.ToBytes()
			Expect(err).NotTo(HaveOccurred())
			sm.ParseAndProcessRecord(serializer, raw)
			return sm.ListenToWriteChannel().Msg
		}

		It("counts decoded signals when JSON encoding fails without dispatching the record", func() {
			vin := requestIdentity.DeviceID
			conf.TransmitDecodedRecords = true
			spy := trackVIN("V")
			payload, err := proto.Marshal(&protos.Payload{
				// The wire format permits this timestamp, but protobuf JSON rejects it.
				CreatedAt: &timestamppb.Timestamp{Nanos: -1},
				Data:      []*protos.Datum{{Key: protos.Field_VehicleName}, {Key: protos.Field_Version}},
			})
			Expect(err).NotTo(HaveOccurred())
			msg := messages.StreamMessage{TXID: []byte("json-error"), SenderID: []byte(vin), MessageTopic: []byte("V"), Payload: payload}

			before := signalCounts("V", vin)
			response, err := messages.StreamMessageFromBytes(processMessage(msg))
			Expect(err).NotTo(HaveOccurred())
			Expect(response.TXID).To(Equal(msg.TXID))
			Expect(string(response.Payload)).To(Equal("incorrect message format"))
			Expect(spy.captured).To(BeEmpty())
			after := signalCounts("V", vin)
			Expect(after["signal_count"] - before["signal_count"]).To(Equal(2.0))
			Expect(after["vin_signal_count"] - before["vin_signal_count"]).To(Equal(2.0))
		})

		It("dispatches and acknowledges an empty alerts record without creating signal metrics", func() {
			vin := requestIdentity.DeviceID
			spy := trackVIN("alerts")
			payload, err := proto.Marshal(&protos.VehicleAlerts{Vin: vin})
			Expect(err).NotTo(HaveOccurred())
			msg := messages.StreamMessage{TXID: []byte("empty"), SenderID: []byte(vin), MessageTopic: []byte("alerts"), Payload: payload}

			before := signalCounts("alerts", vin)
			ack, err := messages.StreamAckMessageFromBytes(processMessage(msg))
			Expect(err).NotTo(HaveOccurred())
			Expect(ack.TXID).To(Equal(msg.TXID))
			Expect(spy.captured).To(HaveLen(1))
			after := signalCounts("alerts", vin)
			Expect(after).NotTo(HaveKey("vin_signal_count"))
			Expect(after).To(Equal(before))
		})

		It("reports a malformed payload and counts only the next valid record", func() {
			msg := messages.StreamMessage{
				TXID: []byte("bad"), SenderID: []byte(requestIdentity.SenderID),
				MessageTopic: []byte("V"), Payload: []byte{0xff},
			}
			before := signalCounts("V", requestIdentity.DeviceID)
			response, err := messages.StreamMessageFromBytes(processMessage(msg))
			Expect(err).NotTo(HaveOccurred())
			Expect(response.TXID).To(Equal(msg.TXID))
			Expect(string(response.Payload)).To(Equal("incorrect message format"))
			Expect(sm.RecordsStats).To(BeEmpty())
			Expect(signalCounts("V", requestIdentity.DeviceID)).To(Equal(before))

			msg.TXID = []byte("good")
			msg.Payload, err = proto.Marshal(&protos.Payload{Data: []*protos.Datum{{Key: protos.Field_Version}}})
			Expect(err).NotTo(HaveOccurred())
			ack, err := messages.StreamAckMessageFromBytes(processMessage(msg))
			Expect(err).NotTo(HaveOccurred())
			Expect(ack.TXID).To(Equal(msg.TXID))
			after := signalCounts("V", requestIdentity.DeviceID)
			Expect(after["signal_count"] - before["signal_count"]).To(Equal(1.0))
		})

		It("rejects text as binary", func() {
			record := []byte("D4,test,1234,{\"mydata\":42}")
			sm.ParseAndProcessRecord(serializer, record)

			msg := sm.ListenToWriteChannel()
			Expect(msg.MsgType).To(Equal(2))
			strMsg, err := messages.StreamMessageFromBytes(msg.Msg)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(strMsg.Payload)).To(Equal("incorrect message format"))
		})

		It("unknown message type returns error", func() {
			sm.ParseAndProcessRecord(serializer, []byte{})

			msg := sm.ListenToWriteChannel()
			Expect(msg.MsgType).To(Equal(2))
			envelope, _, err := tesla.FlatbuffersEnvelopeFromBytes(msg.Msg)
			Expect(err).NotTo(HaveOccurred())
			Expect(envelope.MessageType()).To(Equal(tesla.MessageFlatbuffersStreamAck))
			lastLogEntry := hook.LastEntry()
			Expect(lastLogEntry.Message).To(ContainSubstring("unknown_message_type_error"))
		})

		It("returns error for unknown topic and unmatched sender", func() {
			record := messages.StreamMessage{TXID: []byte("1234"), MessageTopic: []byte("canlogs"), Payload: []byte("data")}
			recordMsg, err := record.ToBytes()
			Expect(err).NotTo(HaveOccurred())

			sm.ParseAndProcessRecord(serializer, recordMsg)
			msg := sm.ListenToWriteChannel()
			Expect(msg.MsgType).To(Equal(2))

			streamMessage, err := messages.StreamMessageFromBytes(msg.Msg)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(streamMessage.Payload)).To(Equal("incorrect message format"))
			firstEntry := hook.Entries[0]
			Expect(firstEntry.Message).To(ContainSubstring("unexpected_sender_id"))
			lastLogEntry := hook.LastEntry()
			Expect(lastLogEntry.Message).To(ContainSubstring("unexpected_record"))
		})

		It("topic is verified and no matching sender", func() {
			record := messages.StreamMessage{TXID: []byte("1234"), SenderID: []byte("SOMEOTHERVIN"), MessageTopic: []byte("D4"), Payload: []byte("data")}
			recordMsg, err := record.ToBytes()
			Expect(err).NotTo(HaveOccurred())

			sm.ParseAndProcessRecord(serializer, recordMsg)
			Expect(hook.Entries).To(HaveLen(0))
		})

		It("topic is not verified, but sender matches", func() {
			record := messages.StreamMessage{TXID: []byte("1234"), SenderID: []byte("vehicle_device.42"), MessageTopic: []byte("canlogs"), Payload: []byte("data")}
			recordMsg, err := record.ToBytes()
			Expect(err).NotTo(HaveOccurred())

			sm.ParseAndProcessRecord(serializer, recordMsg)

			msg := sm.ListenToWriteChannel()
			Expect(msg.MsgType).To(Equal(2))

			streamMessage, err := messages.StreamAckMessageFromBytes(msg.Msg)
			Expect(err).NotTo(HaveOccurred())
			Expect(hook.Entries).To(HaveLen(0))

			Expect(string(streamMessage.MessageTopic)).To(Equal("canlogs"))
		})

		It("empty network interface", func() {
			Expect(sm.GetNetworkInterface()).To(BeEmpty())
		})

		It("with request in context", func() {
			req, err := http.NewRequest("GET", "/test", nil)
			Expect(err).NotTo(HaveOccurred())
			req.Header.Add("X-Network-Interface", "cellular")
			ctx := context.WithValue(context.Background(), streaming.SocketContext, map[string]interface{}{"request": req})
			sm := streaming.NewSocketManager(ctx, requestIdentity, nil, conf, logger)
			Expect(sm.GetNetworkInterface()).To(Equal("cellular"))
		})
	})
})
