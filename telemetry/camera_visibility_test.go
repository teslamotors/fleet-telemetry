package telemetry_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/messages"
	"github.com/teslamotors/fleet-telemetry/protos"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

var _ = Describe("Camera visibility tracking", func() {
	var (
		logger     *logrus.Logger
		serializer *telemetry.BinarySerializer
	)

	BeforeEach(func() {
		logger, _ = logrus.NoOpLogger()
		serializer = telemetry.NewBinarySerializer(
			&telemetry.RequestIdentity{
				DeviceID: "42",
				SenderID: "vehicle_device.42",
			},
			map[string][]telemetry.Producer{"alerts": nil},
			logger,
		)
		telemetry.ResetCameraVisibility()
	})

	newAlerts := func(alerts ...*protos.VehicleAlert) *protos.VehicleAlerts {
		return &protos.VehicleAlerts{
			Vin:       "42",
			CreatedAt: timestamppb.Now(),
			Alerts:    alerts,
		}
	}

	// newAlertsRecord builds a valid stream message on the `alerts` topic.
	newAlertsRecord := func(alerts *protos.VehicleAlerts) []byte {
		payload, err := proto.Marshal(alerts)
		Expect(err).NotTo(HaveOccurred())

		message := messages.StreamMessage{
			TXID:         []byte("tx-1"),
			SenderID:     []byte("vehicle_device.42"),
			MessageTopic: []byte("alerts"),
			Payload:      payload,
		}
		recordMsg, err := message.ToBytes()
		Expect(err).NotTo(HaveOccurred())
		return recordMsg
	}

	When("a camera obstruction alert is received while parked", func() {
		It("reports the vehicle as obstructed with the camera name", func() {
			started := timestamppb.Now()

			record, err := telemetry.NewRecord(
				serializer,
				newAlertsRecord(newAlerts(
					&protos.VehicleAlert{
						Name:      "APP_w463_selfDrivingCamObstrcted",
						Audiences: []protos.Audience{protos.Audience_Customer},
						StartedAt: started,
					},
					&protos.VehicleAlert{Name: "APP_unrelated_alert"},
				)),
				"socket-1",
				false,
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(record.Vin).To(Equal("42"))

			status, ok := telemetry.CameraVisibilityFor("42")
			Expect(ok).To(BeTrue())
			Expect(status.Obstructed).To(BeTrue())
			Expect(status.Status).To(Equal("obstructed"))
			Expect(status.Vin).To(Equal("42"))
			Expect(status.UpdatedAt).To(BeNumerically(">", 0))

			// Only camera obstruction alerts are surfaced; unrelated alerts
			// are ignored.
			Expect(status.Alerts).To(HaveLen(1))
			Expect(status.Alerts[0].Name).To(Equal("APP_w463_selfDrivingCamObstrcted"))
			Expect(status.Alerts[0].Camera).To(Equal("self_driving"))
		})

		It("keeps one entry per active camera alert across updates", func() {
			_, err := telemetry.NewRecord(serializer, newAlertsRecord(
				newAlerts(&protos.VehicleAlert{Name: "APP_w210_camObstrcted"}),
			), "socket-1", false)
			Expect(err).NotTo(HaveOccurred())

			_, err = telemetry.NewRecord(serializer, newAlertsRecord(
				newAlerts(
					&protos.VehicleAlert{Name: "APP_w210_camObstrcted"},
					&protos.VehicleAlert{Name: "APP_w304_lssCamBlockedStatus"},
				),
			), "socket-1", false)
			Expect(err).NotTo(HaveOccurred())

			status, ok := telemetry.CameraVisibilityFor("42")
			Expect(ok).To(BeTrue())
			Expect(status.Alerts).To(HaveLen(2))
			Expect(status.Obstructed).To(BeTrue())
		})

		It("clears the obstruction when the alert ends", func() {
			_, err := telemetry.NewRecord(serializer, newAlertsRecord(
				newAlerts(&protos.VehicleAlert{Name: "APP_w423_cameraVisPopUpForward"}),
			), "socket-1", false)
			Expect(err).NotTo(HaveOccurred())

			status, _ := telemetry.CameraVisibilityFor("42")
			Expect(status.Obstructed).To(BeTrue())

			_, err = telemetry.NewRecord(serializer, newAlertsRecord(
				newAlerts(&protos.VehicleAlert{
					Name:      "APP_w423_cameraVisPopUpForward",
					StartedAt: timestamppb.Now(),
					EndedAt:   timestamppb.Now(),
				}),
			), "socket-1", false)
			Expect(err).NotTo(HaveOccurred())

			status, _ = telemetry.CameraVisibilityFor("42")
			Expect(status.Obstructed).To(BeFalse())
			Expect(status.Status).To(Equal("clear"))
			Expect(status.Alerts).To(BeEmpty())
		})

		It("keeps vehicles isolated and reports unknown VINs", func() {
			_, err := telemetry.NewRecord(serializer, newAlertsRecord(
				newAlerts(&protos.VehicleAlert{Name: "APP_w210_camObstrcted"}),
			), "socket-1", false)
			Expect(err).NotTo(HaveOccurred())

			_, ok := telemetry.CameraVisibilityFor("unknown-vin")
			Expect(ok).To(BeFalse())

			all := telemetry.AllCameraVisibilities()
			Expect(all).To(HaveKey("42"))
			Expect(all).ToNot(HaveKey("unknown-vin"))
			Expect(all["42"].Obstructed).To(BeTrue())
		})

		It("ignores non-alert record types", func() {
			_, err := telemetry.NewRecord(serializer, newAlertsRecord(
				newAlerts(&protos.VehicleAlert{Name: "APP_w210_camObstrcted"}),
			), "socket-1", false)
			Expect(err).NotTo(HaveOccurred())

			// A plain data record must not reset or alter the tracked status.
			vMessage := messages.StreamMessage{
				TXID:         []byte("tx-2"),
				SenderID:     []byte("vehicle_device.42"),
				MessageTopic: []byte("D4"),
				Payload:      []byte("not-an-alert"),
			}
			vMsg, err := vMessage.ToBytes()
			Expect(err).NotTo(HaveOccurred())
			_, err = telemetry.NewRecord(serializer, vMsg, "socket-1", false)
			Expect(err).NotTo(HaveOccurred())

			status, ok := telemetry.CameraVisibilityFor("42")
			Expect(ok).To(BeTrue())
			Expect(status.Obstructed).To(BeTrue())
		})

	})
})
