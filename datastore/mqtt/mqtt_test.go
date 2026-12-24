package mqtt_test

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	pahomqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/sirupsen/logrus/hooks/test"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/teslamotors/fleet-telemetry/messages"
	"github.com/teslamotors/fleet-telemetry/protos"
	"github.com/teslamotors/fleet-telemetry/server/airbrake"

	"github.com/teslamotors/fleet-telemetry/datastore/mqtt"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/metrics"
	"github.com/teslamotors/fleet-telemetry/telemetry"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type MockMQTTClient struct {
	ConnectFunc           func() pahomqtt.Token
	PublishFunc           func(topic string, qos byte, retained bool, payload interface{}) pahomqtt.Token
	DisconnectFunc        func(quiesce uint)
	IsConnectedFunc       func() bool
	IsConnectionOpenFunc  func() bool
	SubscribeFunc         func(topic string, qos byte, callback pahomqtt.MessageHandler) pahomqtt.Token
	SubscribeMultipleFunc func(filters map[string]byte, callback pahomqtt.MessageHandler) pahomqtt.Token
	UnsubscribeFunc       func(topics ...string) pahomqtt.Token
	AddRouteFunc          func(topic string, callback pahomqtt.MessageHandler)
	OptionsReaderFunc     func() pahomqtt.ClientOptionsReader
}

func (m *MockMQTTClient) Connect() pahomqtt.Token {
	return m.ConnectFunc()
}

func (m *MockMQTTClient) Publish(topic string, qos byte, retained bool, payload interface{}) pahomqtt.Token {
	return m.PublishFunc(topic, qos, retained, payload)
}

func (m *MockMQTTClient) Disconnect(quiesce uint) {
	m.DisconnectFunc(quiesce)
}

func (m *MockMQTTClient) IsConnected() bool {
	return m.IsConnectedFunc()
}

func (m *MockMQTTClient) IsConnectionOpen() bool {
	return m.IsConnectionOpenFunc()
}

func (m *MockMQTTClient) Subscribe(topic string, qos byte, callback pahomqtt.MessageHandler) pahomqtt.Token {
	return m.SubscribeFunc(topic, qos, callback)
}

func (m *MockMQTTClient) SubscribeMultiple(filters map[string]byte, callback pahomqtt.MessageHandler) pahomqtt.Token {
	return m.SubscribeMultipleFunc(filters, callback)
}

func (m *MockMQTTClient) Unsubscribe(topics ...string) pahomqtt.Token {
	return m.UnsubscribeFunc(topics...)
}

func (m *MockMQTTClient) AddRoute(topic string, callback pahomqtt.MessageHandler) {
	m.AddRouteFunc(topic, callback)
}

func (m *MockMQTTClient) DeleteRoute(_ string) {}

func (m *MockMQTTClient) OptionsReader() pahomqtt.ClientOptionsReader {
	return m.OptionsReaderFunc()
}

type MockToken struct {
	WaitFunc        func() bool
	WaitTimeoutFunc func(time.Duration) bool
	DoneFunc        func() <-chan struct{}
	ErrorFunc       func() error
}

func (m *MockToken) Wait() bool {
	return m.WaitFunc()
}

func (m *MockToken) WaitTimeout(d time.Duration) bool {
	return m.WaitTimeoutFunc(d)
}

func (m *MockToken) Done() <-chan struct{} {
	return m.DoneFunc()
}

func (m *MockToken) Error() error {
	return m.ErrorFunc()
}

var (
	publishedTopics = make(map[string][]byte)
	connectionOpen  = true
	clientOptions   *pahomqtt.ClientOptions
	onPublish       func()
)

func resetPublishedTopics() {
	publishedTopics = make(map[string][]byte)
}

func mockPahoNewClient(opts *pahomqtt.ClientOptions) pahomqtt.Client {
	clientOptions = opts
	return &MockMQTTClient{

		ConnectFunc: func() pahomqtt.Token {
			return &MockToken{
				WaitFunc:  func() bool { return true },
				ErrorFunc: func() error { return nil },
			}
		},
		IsConnectedFunc: func() bool {
			return true
		},
		IsConnectionOpenFunc: func() bool {
			return connectionOpen
		},
		PublishFunc: func(topic string, _ byte, _ bool, payload interface{}) pahomqtt.Token {
			publishedTopics[topic] = payload.([]byte)
			if onPublish != nil {
				onPublish()
			}
			return &MockToken{
				WaitTimeoutFunc: func(_ time.Duration) bool { return true },
				WaitFunc:        func() bool { return true },
				ErrorFunc:       func() error { return nil },
			}
		},
	}
}

var _ = Describe("MQTTProducer", func() {
	var (
		mockLogger        *logrus.Logger
		mockCollector     metrics.MetricCollector
		mockConfig        *mqtt.Config
		mockAirbrake      *airbrake.Handler
		originalNewClient func(*pahomqtt.ClientOptions) pahomqtt.Client
		loggerHook        *test.Hook
		serializer        *telemetry.BinarySerializer
	)

	BeforeEach(func() {
		resetPublishedTopics()
		connectionOpen = true
		onPublish = nil
		originalNewClient = mqtt.PahoNewClient
		mqtt.PahoNewClient = mockPahoNewClient

		mockLogger, loggerHook = logrus.NoOpLogger()
		mockCollector = metrics.NewCollector(nil, mockLogger)
		mockAirbrake = airbrake.NewAirbrakeHandler(nil)
		mockConfig = &mqtt.Config{
			Broker:    "tcp://localhost:1883",
			ClientID:  "test-client",
			Username:  "testuser",
			Password:  "testpass",
			TopicBase: "test/topic",
			QoS:       1,
			Retained:  false,
		}

		serializer = telemetry.NewBinarySerializer(
			&telemetry.RequestIdentity{
				DeviceID: "TEST123",
				SenderID: "vehicle_device.TEST123",
			},
			map[string][]telemetry.Producer{},
			mockLogger,
		)

	})

	AfterEach(func() {
		mqtt.PahoNewClient = originalNewClient
	})

	Describe("Produce", func() {
		It("should publish MQTT messages for each field in the payload", func() {
			producer, err := mqtt.NewProducer(
				context.Background(),
				mockConfig,
				mockCollector,
				"test_namespace",
				mockAirbrake,
				nil,
				nil,
				mockLogger,
			)
			Expect(err).NotTo(HaveOccurred())

			payload := &protos.Payload{
				Vin: "TEST123",
				Data: []*protos.Datum{
					{
						Key: protos.Field_VehicleName,
						Value: &protos.Value{
							Value: &protos.Value_StringValue{StringValue: "My Tesla"},
						},
					},
					{
						Key: protos.Field_TimeToFullCharge,
						Value: &protos.Value{
							Value: &protos.Value_Invalid{Invalid: true},
						},
					},
					{
						Key: protos.Field_Location,
						Value: &protos.Value{
							Value: &protos.Value_LocationValue{
								LocationValue: &protos.LocationValue{
									Latitude:  37.7749,
									Longitude: -122.4194,
								},
							},
						},
					},
					{
						Key: protos.Field_BatteryLevel,
						Value: &protos.Value{
							Value: &protos.Value_FloatValue{FloatValue: 75.5},
						},
					},
				},
				CreatedAt: timestamppb.Now(),
			}

			payloadBytes, err := proto.Marshal(payload)
			Expect(err).NotTo(HaveOccurred())

			// Create stream message
			message := messages.StreamMessage{
				TXID:         []byte("1234"),
				SenderID:     []byte("vehicle_device.TEST123"),
				MessageTopic: []byte("V"),
				Payload:      payloadBytes,
			}
			msgBytes, err := message.ToBytes()
			Expect(err).NotTo(HaveOccurred())

			// Create record properly using NewRecord
			record, err := telemetry.NewRecord(serializer, msgBytes, "1", true)
			Expect(err).NotTo(HaveOccurred())

			producer.Produce(record)

			Expect(publishedTopics).To(HaveLen(4))

			vehicleNameTopic := "test/topic/TEST123/v/VehicleName"
			invalidTopic := "test/topic/TEST123/v/TimeToFullCharge"
			locationTopic := "test/topic/TEST123/v/Location"
			batteryLevelTopic := "test/topic/TEST123/v/BatteryLevel"

			vehicleNameValue := "\"My Tesla\""
			invalidValue := "null"
			locationValue := "{\"latitude\":37.7749,\"longitude\":-122.4194}"
			batterLevelValue := "75.5"

			Expect(publishedTopics).To(HaveKey(vehicleNameTopic))
			Expect(publishedTopics).To(HaveKey(invalidTopic))
			Expect(publishedTopics).To(HaveKey(locationTopic))
			Expect(publishedTopics).To(HaveKey(batteryLevelTopic))
			Expect(publishedTopics[vehicleNameTopic]).To(Equal([]byte(vehicleNameValue)))
			Expect(publishedTopics[invalidTopic]).To(Equal([]byte(invalidValue)))
			Expect(publishedTopics[locationTopic]).To(Equal([]byte(locationValue)))
			Expect(publishedTopics[batteryLevelTopic]).To(Equal([]byte(batterLevelValue)))
		})

		It("should publish MQTT messages for vehicle alerts", func() {

			producer, err := mqtt.NewProducer(
				context.Background(),
				mockConfig,
				mockCollector,
				"test_namespace",
				mockAirbrake,
				nil,
				nil,
				mockLogger,
			)
			Expect(err).NotTo(HaveOccurred())

			alerts := &protos.VehicleAlerts{
				Vin: "TEST123",
				Alerts: []*protos.VehicleAlert{
					{
						Name:      "TestAlert1",
						StartedAt: timestamppb.Now(),
						EndedAt:   nil,
						Audiences: []protos.Audience{protos.Audience_Customer, protos.Audience_Service},
					},
					{
						Name:      "TestAlert2",
						StartedAt: timestamppb.Now(),
						EndedAt:   timestamppb.Now(),
						Audiences: []protos.Audience{protos.Audience_ServiceFix},
					},
				},
				CreatedAt: timestamppb.Now(),
			}

			alertsBytes, err := proto.Marshal(alerts)
			Expect(err).NotTo(HaveOccurred())

			// Create stream message
			message := messages.StreamMessage{
				TXID:         []byte("1234"),
				SenderID:     []byte("vehicle_device.TEST123"),
				MessageTopic: []byte("alerts"),
				Payload:      alertsBytes,
			}
			msgBytes, err := message.ToBytes()
			Expect(err).NotTo(HaveOccurred())

			// Create record properly using NewRecord
			record, err := telemetry.NewRecord(serializer, msgBytes, "1", true)
			Expect(err).NotTo(HaveOccurred())

			producer.Produce(record)

			Expect(publishedTopics).To(HaveLen(4))

			alert1CurrentTopic := "test/topic/TEST123/alerts/TestAlert1/current"
			alert1HistoryTopic := "test/topic/TEST123/alerts/TestAlert1/history"
			alert2CurrentTopic := "test/topic/TEST123/alerts/TestAlert2/current"
			alert2HistoryTopic := "test/topic/TEST123/alerts/TestAlert2/history"

			Expect(publishedTopics).To(HaveKey(alert1CurrentTopic))
			Expect(publishedTopics).To(HaveKey(alert1HistoryTopic))
			Expect(publishedTopics).To(HaveKey(alert2CurrentTopic))
			Expect(publishedTopics).To(HaveKey(alert2HistoryTopic))

			var alert1Current, alert2Current map[string]interface{}
			var alert1History, alert2History []map[string]interface{}
			Expect(json.Unmarshal(publishedTopics[alert1CurrentTopic], &alert1Current)).NotTo(HaveOccurred())
			Expect(json.Unmarshal(publishedTopics[alert1HistoryTopic], &alert1History)).NotTo(HaveOccurred())
			Expect(json.Unmarshal(publishedTopics[alert2CurrentTopic], &alert2Current)).NotTo(HaveOccurred())
			Expect(json.Unmarshal(publishedTopics[alert2HistoryTopic], &alert2History)).NotTo(HaveOccurred())

			Expect(alert1Current).To(HaveKey("StartedAt"))
			Expect(alert1Current).NotTo(HaveKey("EndedAt"))
			Expect(alert1Current["Audiences"]).To(ConsistOf("Customer", "Service"))

			Expect(alert2Current).To(HaveKey("StartedAt"))
			Expect(alert2Current).To(HaveKey("EndedAt"))
			Expect(alert2Current["Audiences"]).To(ConsistOf("ServiceFix"))

			Expect(alert1History).To(BeAssignableToTypeOf([]map[string]interface{}{}))
			Expect(alert2History).To(BeAssignableToTypeOf([]map[string]interface{}{}))
		})

		It("should publish MQTT messages for vehicle errors", func() {
			producer, err := mqtt.NewProducer(
				context.Background(),
				mockConfig,
				mockCollector,
				"test_namespace",
				nil,
				nil,
				nil,
				mockLogger,
			)
			Expect(err).NotTo(HaveOccurred())

			vehicleErrors := &protos.VehicleErrors{
				Vin: "TEST123",
				Errors: []*protos.VehicleError{
					{
						Name:      "TestError1",
						Body:      "This is a test error",
						Tags:      map[string]string{"tag1": "value1", "tag2": "value2"},
						CreatedAt: timestamppb.Now(),
					},
					{
						Name:      "TestError2",
						Body:      "This is another test error",
						Tags:      map[string]string{"tagA": "valueA"},
						CreatedAt: timestamppb.Now(),
					},
				},
				CreatedAt: timestamppb.Now(),
			}

			errorsBytes, err := proto.Marshal(vehicleErrors)
			Expect(err).NotTo(HaveOccurred())

			message := messages.StreamMessage{
				TXID:         []byte("1234"),
				SenderID:     []byte("vehicle_device.TEST123"),
				MessageTopic: []byte("errors"),
				Payload:      errorsBytes,
			}
			msgBytes, err := message.ToBytes()
			Expect(err).NotTo(HaveOccurred())

			// Create record properly using NewRecord
			record, err := telemetry.NewRecord(serializer, msgBytes, "1", true)
			Expect(err).NotTo(HaveOccurred())

			producer.Produce(record)

			Expect(publishedTopics).To(HaveLen(2))

			error1Topic := "test/topic/TEST123/errors/TestError1"
			error2Topic := "test/topic/TEST123/errors/TestError2"

			Expect(publishedTopics).To(HaveKey(error1Topic))
			Expect(publishedTopics).To(HaveKey(error2Topic))

			var error1, error2 map[string]interface{}
			Expect(json.Unmarshal(publishedTopics[error1Topic], &error1)).NotTo(HaveOccurred())
			Expect(json.Unmarshal(publishedTopics[error2Topic], &error2)).NotTo(HaveOccurred())

			Expect(error1).To(HaveKey("Body"))
			Expect(error1["Body"]).To(Equal("This is a test error"))
			Expect(error1["Tags"]).To(HaveKeyWithValue("tag1", "value1"))
			Expect(error1["Tags"]).To(HaveKeyWithValue("tag2", "value2"))
			Expect(error1).To(HaveKey("CreatedAt"))

			Expect(error2).To(HaveKey("Body"))
			Expect(error2["Body"]).To(Equal("This is another test error"))
			Expect(error2["Tags"]).To(HaveKeyWithValue("tagA", "valueA"))
			Expect(error2).To(HaveKey("CreatedAt"))
		})

		It("should handle timeouts when publishing MQTT messages", func() {
			// Mock a slow publish function that always times out
			mqtt.PahoNewClient = func(_ *pahomqtt.ClientOptions) pahomqtt.Client {
				return &MockMQTTClient{
					ConnectFunc: func() pahomqtt.Token {
						return &MockToken{
							WaitFunc:  func() bool { return true },
							ErrorFunc: func() error { return nil },
						}
					},
					IsConnectedFunc: func() bool {
						return true
					},
					IsConnectionOpenFunc: func() bool {
						return true
					},
					PublishFunc: func(_ string, _ byte, _ bool, _ interface{}) pahomqtt.Token {
						return &MockToken{
							WaitTimeoutFunc: func(_ time.Duration) bool { return false },
							WaitFunc:        func() bool { return false },
							ErrorFunc:       func() error { return pahomqtt.TimedOut },
						}
					},
				}
			}

			producer, err := mqtt.NewProducer(
				context.Background(),
				mockConfig,
				mockCollector,
				"test_namespace",
				mockAirbrake,
				nil,
				nil,
				mockLogger,
			)
			Expect(err).NotTo(HaveOccurred())

			payload := &protos.Payload{
				Vin: "TEST123",
				Data: []*protos.Datum{
					{
						Key: protos.Field_VehicleName,
						Value: &protos.Value{
							Value: &protos.Value_StringValue{StringValue: "My Tesla"},
						},
					},
				},
				CreatedAt: timestamppb.Now(),
			}

			payloadBytes, err := proto.Marshal(payload)
			Expect(err).NotTo(HaveOccurred())

			message := messages.StreamMessage{
				TXID:         []byte("1234"),
				SenderID:     []byte("vehicle_device.TEST123"),
				MessageTopic: []byte("V"),
				Payload:      payloadBytes,
			}
			msgBytes, err := message.ToBytes()
			Expect(err).NotTo(HaveOccurred())

			// Create record properly using NewRecord
			record, err := telemetry.NewRecord(serializer, msgBytes, "1", true)
			Expect(err).NotTo(HaveOccurred())

			producer.Produce(record)

			// Check that an error was logged
			Expect(loggerHook.LastEntry().Message).To(Equal("mqtt_publish_error"))

		})

		Context("with a name that is not a valid MQTT topic level", func() {
			var (
				producer telemetry.Producer
				ackChan  chan *telemetry.Record
			)

			BeforeEach(func() {
				var err error
				ackChan = make(chan *telemetry.Record, 1)
				producer, err = mqtt.NewProducer(
					context.Background(),
					mockConfig,
					mockCollector,
					"test_namespace",
					mockAirbrake,
					ackChan,
					map[string]interface{}{"alerts": true, "errors": true},
					mockLogger,
				)
				Expect(err).NotTo(HaveOccurred())
			})

			DescribeTable("rejects the record without publishing or acking",
				func(topic string, msg proto.Message) {
					producer.Produce(newTestRecord(serializer, topic, msg))

					Expect(publishedTopics).To(BeEmpty())
					Expect(ackChan).NotTo(Receive())
					Expect(loggerHook.LastEntry().Message).To(Equal("mqtt_process_payload_error"))
				},
				Entry("alert name with +", "alerts", &protos.VehicleAlerts{
					Vin: "TEST123",
					Alerts: []*protos.VehicleAlert{
						{Name: "GoodAlert", StartedAt: timestamppb.Now()},
						{Name: "Bad+Alert", StartedAt: timestamppb.Now()},
					},
				}),
				Entry("alert name with #", "alerts", &protos.VehicleAlerts{
					Vin:    "TEST123",
					Alerts: []*protos.VehicleAlert{{Name: "Bad#Alert", StartedAt: timestamppb.Now()}},
				}),
				Entry("error name with +", "errors", &protos.VehicleErrors{
					Vin: "TEST123",
					Errors: []*protos.VehicleError{
						{Name: "GoodError", CreatedAt: timestamppb.Now()},
						{Name: "Bad+Error", CreatedAt: timestamppb.Now()},
					},
				}),
				Entry("error name with #", "errors", &protos.VehicleErrors{
					Vin:    "TEST123",
					Errors: []*protos.VehicleError{{Name: "Bad#Error", CreatedAt: timestamppb.Now()}},
				}),
				Entry("error name with a control character", "errors", &protos.VehicleErrors{
					Vin:    "TEST123",
					Errors: []*protos.VehicleError{{Name: "Bad\nError", CreatedAt: timestamppb.Now()}},
				}),
				Entry("error name with a C1 control character", "errors", &protos.VehicleErrors{
					Vin:    "TEST123",
					Errors: []*protos.VehicleError{{Name: "Bad\u0085Error", CreatedAt: timestamppb.Now()}},
				}),
				Entry("alert name with a non-character", "alerts", &protos.VehicleAlerts{
					Vin:    "TEST123",
					Alerts: []*protos.VehicleAlert{{Name: "Bad\uFFFEAlert", StartedAt: timestamppb.Now()}},
				}),
				Entry("alert name with a non-character in the FDD0 block", "alerts", &protos.VehicleAlerts{
					Vin:    "TEST123",
					Alerts: []*protos.VehicleAlert{{Name: "Bad\uFDD0Alert", StartedAt: timestamppb.Now()}},
				}),
				Entry("alert name with a zero-width space", "alerts", &protos.VehicleAlerts{
					Vin:    "TEST123",
					Alerts: []*protos.VehicleAlert{{Name: "Bad\u200BAlert", StartedAt: timestamppb.Now()}},
				}),
			)

			It("publishes a name with characters MQTT allows", func() {
				producer.Produce(newTestRecord(serializer, "errors", &protos.VehicleErrors{
					Vin:    "TEST123",
					Errors: []*protos.VehicleError{{Name: "Fehler: Größe/with space", CreatedAt: timestamppb.Now()}},
				}))

				Expect(publishedTopics).To(HaveKey("test/topic/TEST123/errors/Fehler: Größe/with space"))
				Expect(ackChan).To(Receive())
			})
		})

		Context("reliable ack", func() {
			var (
				producer telemetry.Producer
				ackChan  chan *telemetry.Record
				record   *telemetry.Record
			)

			BeforeEach(func() {
				var err error
				ackChan = make(chan *telemetry.Record, 1)
				producer, err = mqtt.NewProducer(
					context.Background(),
					mockConfig,
					mockCollector,
					"test_namespace",
					mockAirbrake,
					ackChan,
					map[string]interface{}{"V": true},
					mockLogger,
				)
				Expect(err).NotTo(HaveOccurred())

				record = newTestRecord(serializer, "V", &protos.Payload{
					Vin: "TEST123",
					Data: []*protos.Datum{{
						Key:   protos.Field_VehicleName,
						Value: &protos.Value{Value: &protos.Value_StringValue{StringValue: "My Tesla"}},
					}},
					CreatedAt: timestamppb.Now(),
				})
			})

			It("acks once the record is published on an open connection", func() {
				producer.Produce(record)

				Expect(ackChan).To(Receive(Equal(record)))
			})

			It("does not ack while the connection is not open", func() {
				connectionOpen = false

				producer.Produce(record)

				Expect(publishedTopics).To(HaveLen(1))
				Expect(ackChan).NotTo(Receive())
				Expect(loggerHook.LastEntry().Message).To(Equal("mqtt_connection_not_open"))
			})

			It("does not ack when paho starts a reconnect while the record is published", func() {
				Expect(clientOptions.OnReconnecting).NotTo(BeNil())
				onPublish = func() { clientOptions.OnReconnecting(nil, clientOptions) }

				producer.Produce(record)

				Expect(publishedTopics).To(HaveLen(1))
				Expect(ackChan).NotTo(Receive())
				Expect(loggerHook.LastEntry().Message).To(Equal("mqtt_connection_not_open"))
			})

			It("does not check the connection for a record type without reliable ack", func() {
				connectionOpen = false
				producer, err := mqtt.NewProducer(
					context.Background(),
					mockConfig,
					mockCollector,
					"test_namespace",
					mockAirbrake,
					ackChan,
					map[string]interface{}{"alerts": true},
					mockLogger,
				)
				Expect(err).NotTo(HaveOccurred())

				producer.Produce(record)

				Expect(publishedTopics).To(HaveLen(1))
				Expect(ackChan).NotTo(Receive())
				Expect(loggerHook.AllEntries()).NotTo(ContainElement(HaveField("Message", "mqtt_connection_not_open")))
			})
		})
	})

	Describe("Connect", func() {
		var connectAttempts atomic.Int64
		var attemptMu sync.Mutex
		var attemptTimes []time.Time

		resetConnectState := func() {
			connectAttempts.Store(0)
			attemptMu.Lock()
			attemptTimes = nil
			attemptMu.Unlock()
		}

		// failThenSucceedClient returns a mock whose Connect succeeds only
		// after succeedAfter failed attempts, recording each attempt's time.
		failThenSucceedClient := func(succeedAfter int64) *MockMQTTClient {
			return &MockMQTTClient{
				ConnectFunc: func() pahomqtt.Token {
					n := connectAttempts.Add(1)
					attemptMu.Lock()
					attemptTimes = append(attemptTimes, time.Now())
					attemptMu.Unlock()
					if n > succeedAfter {
						return &MockToken{
							WaitTimeoutFunc: func(_ time.Duration) bool { return true },
							WaitFunc:        func() bool { return true },
							ErrorFunc:       func() error { return nil },
						}
					}
					// Simulate an unreachable broker: the connect token never
					// completes within the timeout.
					return &MockToken{
						WaitTimeoutFunc: func(_ time.Duration) bool { return false },
						WaitFunc:        func() bool { return false },
						ErrorFunc:       func() error { return pahomqtt.TimedOut },
					}
				},
				IsConnectedFunc: func() bool { return true },
			}
		}

		newTestProducer := func(ctx context.Context) *mqtt.Producer {
			producer, err := mqtt.NewProducer(
				ctx,
				mockConfig,
				mockCollector,
				"test_namespace",
				mockAirbrake,
				nil,
				nil,
				mockLogger,
			)
			Expect(err).NotTo(HaveOccurred())
			return producer.(*mqtt.Producer)
		}

		It("returns nil without retrying when the broker connects on the first attempt", func() {
			resetConnectState()
			mqtt.PahoNewClient = func(_ *pahomqtt.ClientOptions) pahomqtt.Client {
				return failThenSucceedClient(0)
			}

			producer := newTestProducer(context.Background())
			Expect(producer.Connect()).To(Succeed())

			Expect(connectAttempts.Load()).To(Equal(int64(1)))
			Consistently(func() int64 { return connectAttempts.Load() }, 200*time.Millisecond, 20*time.Millisecond).Should(Equal(int64(1)))
			Expect(loggerHook.LastEntry().Message).To(Equal("mqtt_connected"))
		})

		It("returns nil and retries in the background until the broker becomes reachable", func() {
			resetConnectState()
			mqtt.PahoNewClient = func(_ *pahomqtt.ClientOptions) pahomqtt.Client {
				return failThenSucceedClient(2)
			}
			mockConfig.ConnectRetryInterval = 50

			producer := newTestProducer(context.Background())

			// Must not fail startup: returns nil even though the broker is down.
			Expect(producer.Connect()).To(Succeed())
			Expect(connectAttempts.Load()).To(Equal(int64(1)))
			Expect(loggerHook.LastEntry().Message).To(Equal("mqtt_connect_error"))

			// Background retries keep firing until the third attempt succeeds...
			Eventually(func() int64 { return connectAttempts.Load() }, 5*time.Second, 10*time.Millisecond).Should(BeNumerically(">=", 3))
			Eventually(func() string { return loggerHook.LastEntry().Message }, 5*time.Second).Should(Equal("mqtt_connected"))

			// ...and stop once connected.
			Consistently(func() int64 { return connectAttempts.Load() }, 300*time.Millisecond, 20*time.Millisecond).Should(Equal(int64(3)))
		})

		It("backs off exponentially between connection retries", func() {
			resetConnectState()
			mqtt.PahoNewClient = func(_ *pahomqtt.ClientOptions) pahomqtt.Client {
				return failThenSucceedClient(1 << 30) // never succeeds
			}
			mockConfig.ConnectRetryInterval = 50

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			producer := newTestProducer(ctx)
			Expect(producer.Connect()).To(Succeed())

			Eventually(func() int64 { return connectAttempts.Load() }, 5*time.Second, 10*time.Millisecond).Should(BeNumerically(">=", 4))
			cancel()

			attemptMu.Lock()
			times := append([]time.Time(nil), attemptTimes...)
			attemptMu.Unlock()

			gaps := []time.Duration{
				times[1].Sub(times[0]),
				times[2].Sub(times[1]),
				times[3].Sub(times[2]),
			}
			// Backoff starts at the configured 50ms retry interval and doubles.
			Expect(gaps[0]).To(BeNumerically(">=", 20*time.Millisecond))
			Expect(gaps[1]).To(BeNumerically(">", gaps[0]))
			Expect(gaps[1]).To(BeNumerically(">=", 60*time.Millisecond))
			Expect(gaps[2]).To(BeNumerically(">", gaps[1]))
			Expect(gaps[2]).To(BeNumerically(">=", 140*time.Millisecond))
		})

		It("stops retrying when the producer context is cancelled", func() {
			resetConnectState()
			mqtt.PahoNewClient = func(_ *pahomqtt.ClientOptions) pahomqtt.Client {
				return failThenSucceedClient(1 << 30) // never succeeds
			}
			mockConfig.ConnectRetryInterval = 50

			ctx, cancel := context.WithCancel(context.Background())

			producer := newTestProducer(ctx)
			Expect(producer.Connect()).To(Succeed())
			Expect(connectAttempts.Load()).To(Equal(int64(1)))

			cancel()
			Consistently(func() int64 { return connectAttempts.Load() }, 300*time.Millisecond, 20*time.Millisecond).Should(Equal(int64(1)))
			Eventually(func() string { return loggerHook.LastEntry().Message }, 5*time.Second).Should(Equal("mqtt_connect_retry_stopped"))
		})
	})
})

func newTestRecord(serializer *telemetry.BinarySerializer, topic string, msg proto.Message) *telemetry.Record {
	payloadBytes, err := proto.Marshal(msg)
	Expect(err).NotTo(HaveOccurred())

	message := messages.StreamMessage{
		TXID:         []byte("1234"),
		SenderID:     []byte("vehicle_device.TEST123"),
		MessageTopic: []byte(topic),
		Payload:      payloadBytes,
	}
	msgBytes, err := message.ToBytes()
	Expect(err).NotTo(HaveOccurred())

	record, err := telemetry.NewRecord(serializer, msgBytes, "1", true)
	Expect(err).NotTo(HaveOccurred())
	return record
}
