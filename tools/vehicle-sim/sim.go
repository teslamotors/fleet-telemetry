package main

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"time"

	"github.com/gorilla/websocket"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/teslamotors/fleet-telemetry/messages"
	"github.com/teslamotors/fleet-telemetry/protos"
)

// SimConfig describes one fake vehicle connection.
type SimConfig struct {
	Host     string
	Port     int
	CAFile   string
	CertFile string
	KeyFile  string
	VIN      string
	Count    int
	Interval time.Duration
	Topic    string
}

func (c SimConfig) addr() string {
	return fmt.Sprintf("wss://%s:%d/", c.Host, c.Port)
}

// Dial opens the mTLS websocket the same way a vehicle does.
func Dial(c SimConfig) (*websocket.Conn, error) {
	caPEM, err := os.ReadFile(c.CAFile)
	if err != nil {
		return nil, fmt.Errorf("read ca: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("ca file %s has no certificates", c.CAFile)
	}
	cert, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("load client keypair: %w", err)
	}

	dialer := &websocket.Dialer{
		TLSClientConfig: &tls.Config{
			RootCAs:      pool,
			Certificates: []tls.Certificate{cert},
			ServerName:   "localhost",
			MinVersion:   tls.VersionTLS12,
		},
		HandshakeTimeout: 10 * time.Second,
	}
	conn, resp, err := dialer.Dial(c.addr(), nil)
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("dial %s: %w (http %s)", c.addr(), err, resp.Status)
		}
		return nil, fmt.Errorf("dial %s: %w", c.addr(), err)
	}
	return conn, nil
}

// BuildPayload makes one plausible payload for the given record topic.
func BuildPayload(topic, vin string, seq int) ([]byte, error) {
	switch topic {
	case "V":
		return proto.Marshal(buildVehicleData(vin, seq))
	case "alerts":
		return proto.Marshal(buildAlerts(vin))
	case "errors":
		return proto.Marshal(buildErrors(vin))
	default:
		return nil, fmt.Errorf("unsupported topic %q, use V, alerts or errors", topic)
	}
}

func buildAlerts(vin string) *protos.VehicleAlerts {
	now := timestamppb.Now()
	return &protos.VehicleAlerts{
		Vin:       vin,
		CreatedAt: now,
		Alerts: []*protos.VehicleAlert{
			{
				Name:      "vehicle_sim_alert",
				Audiences: []protos.Audience{protos.Audience_Customer},
				StartedAt: now,
			},
		},
	}
}

func buildErrors(vin string) *protos.VehicleErrors {
	now := timestamppb.Now()
	return &protos.VehicleErrors{
		Vin:       vin,
		CreatedAt: now,
		Errors: []*protos.VehicleError{
			{
				CreatedAt: now,
				Name:      "vehicle_sim_error",
				Body:      "synthetic error from vehicle-sim",
				Tags:      map[string]string{"source": "vehicle-sim"},
			},
		},
	}
}

func buildVehicleData(vin string, seq int) *protos.Payload {
	speed := 40 + float64(seq%20)
	return &protos.Payload{
		Vin:       vin,
		CreatedAt: timestamppb.Now(),
		Data: []*protos.Datum{
			{Key: protos.Field_VehicleSpeed, Value: &protos.Value{Value: &protos.Value_DoubleValue{DoubleValue: speed}}},
			{Key: protos.Field_Odometer, Value: &protos.Value{Value: &protos.Value_DoubleValue{DoubleValue: 12345.6 + float64(seq)}}},
			{Key: protos.Field_Soc, Value: &protos.Value{Value: &protos.Value_DoubleValue{DoubleValue: 78.5}}},
			{Key: protos.Field_BatteryLevel, Value: &protos.Value{Value: &protos.Value_DoubleValue{DoubleValue: 78.5}}},
			{Key: protos.Field_Gear, Value: &protos.Value{Value: &protos.Value_ShiftStateValue{ShiftStateValue: protos.ShiftState_ShiftStateD}}},
		},
	}
}

// SendOnce writes one record and waits for the server response.
func SendOnce(conn *websocket.Conn, c SimConfig, seq int) (string, error) {
	payload, err := BuildPayload(c.Topic, c.VIN, seq)
	if err != nil {
		return "", err
	}

	msg := messages.StreamMessage{
		TXID:         []byte(fmt.Sprintf("%d", seq)),
		MessageTopic: []byte(c.Topic),
		Payload:      payload,
		CreatedAt:    uint32(time.Now().Unix()),
	}
	msg.SetIdentity("vehicle_device", c.VIN)

	raw, err := msg.ToBytes()
	if err != nil {
		return "", fmt.Errorf("encode stream message: %w", err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, raw); err != nil {
		return "", fmt.Errorf("write: %w", err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, resp, err := conn.ReadMessage()
	if err != nil {
		return "", fmt.Errorf("read ack: %w", err)
	}
	ack, err := messages.StreamAckMessageFromBytes(resp)
	if err != nil {
		return "", fmt.Errorf("decode ack (%d bytes): %w", len(resp), err)
	}
	return fmt.Sprintf("%s/%s", string(ack.Txid()), ack.Topic()), nil
}

// Run connects and sends Count records.
func Run(c SimConfig) error {
	conn, err := Dial(c)
	if err != nil {
		return err
	}
	defer conn.Close()

	fmt.Printf("connected to %s as vin=%s\n", c.addr(), c.VIN)
	for i := 1; i <= c.Count; i++ {
		ack, err := SendOnce(conn, c, i)
		if err != nil {
			return fmt.Errorf("record %d: %w", i, err)
		}
		fmt.Printf("sent record %d, ack=%s\n", i, ack)
		if i < c.Count && c.Interval > 0 {
			time.Sleep(c.Interval)
		}
	}
	return nil
}
