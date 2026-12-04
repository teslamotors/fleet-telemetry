package telemetry

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/protos"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// SizeLimit maximum incoming payload size from the vehicle
	SizeLimit = 1000000 // 1mb
	// https://github.com/protocolbuffers/protobuf-go/blob/6d0a5dbd95005b70501b4cc2c5124dab07a1f4a0/encoding/protojson/well_known_types.go#L591
	maxSecondsInDuration = 315576000000
)

var (
	jsonOptions = protojson.MarshalOptions{
		UseEnumNumbers:  false,
		EmitUnpopulated: true,
		Indent:          ""}
	scientificNotationFloatRegex = regexp.MustCompile(`^[+-]?(\d*\.\d+|\d+\.\d*)([eE][+-]?\d+)$`)
)

// Record is a structs that represents the telemetry records vehicles send to the backend
// vin is used as kafka produce partitioning key by default, can be configured to random
type Record struct {
	ProduceTime         time.Time
	ReceivedTimestamp   int64
	Serializer          *BinarySerializer
	SocketID            string
	Timestamp           int64
	Txid                string
	TxType              string
	TripID              string
	DeviceClientVersion string
	Version             int
	Vin                 string
	// DispatchSeq is the per-VIN count of merged vehicle payloads. Backends use
	// it to notice a gap. Zero means this record did not update vehicle state.
	DispatchSeq            uint64
	PayloadBytes           []byte
	RawBytes               []byte
	transmitDecodedRecords bool
	protoMessage           proto.Message
}

// NewRecord Sanitizes and instantiates a Record from a message
// !! caller expect *Record to not be nil !!
func NewRecord(ts *BinarySerializer, msg []byte, socketID string, transmitDecodedRecords bool) (*Record, error) {
	if len(msg) > SizeLimit {
		return &Record{Serializer: ts, transmitDecodedRecords: transmitDecodedRecords}, ErrMessageTooBig
	}

	rec, err := ts.Deserialize(msg, socketID)
	rec.transmitDecodedRecords = transmitDecodedRecords
	if err != nil {
		return rec, err
	}
	err = rec.applyRecordTransforms()
	return rec, err
}

// Ack returns an ack response from the serializer
func (record *Record) Ack() []byte {
	return record.Serializer.Ack(record)
}

// Error returns an error response from the serializer
func (record *Record) Error(err error) []byte {
	return record.Serializer.Error(err, record)
}

// Metadata converts record to metadata map
func (record *Record) Metadata() map[string]string {
	metadata := make(map[string]string)
	metadata["vin"] = record.Vin
	metadata["receivedat"] = fmt.Sprint(record.ReceivedTimestamp)
	metadata["timestamp"] = fmt.Sprint(record.Timestamp)
	metadata["txid"] = record.Txid
	metadata["txtype"] = record.TxType
	metadata["version"] = fmt.Sprint(record.Version)
	metadata["device_client_version"] = record.DeviceClientVersion
	if record.DispatchSeq > 0 {
		metadata["seq"] = fmt.Sprint(record.DispatchSeq)
	}
	return metadata
}

// Payload returns the bytes of the telemetry record gdata
func (record *Record) Payload() []byte {
	return record.PayloadBytes
}

// GetJSONPayload marshals to JSON if requested
func (record *Record) GetJSONPayload() ([]byte, error) {
	if record.transmitDecodedRecords {
		return record.Payload(), nil
	}
	return record.toJSON()
}

// Raw returns the raw telemetry record
func (record *Record) Raw() []byte {
	return record.RawBytes
}

// LengthRawBytes gets the record's flatbuffer payload byte size
func (record *Record) LengthRawBytes() int {
	record.ensureEncoded()
	return len(record.RawBytes)
}

// Length gets the records byte size
func (record *Record) Length() int {
	return len(record.PayloadBytes)
}

// Encode encodes the records into bytes
func (record *Record) Encode() ([]byte, error) {
	record.ensureEncoded()
	return record.RawBytes, nil
}

// Dispatch uses the configuration to send records to the list of backends/data stores they belong
func (record *Record) Dispatch() {
	logger := record.Serializer.Logger()
	logger.Log(logrus.DEBUG, "dispatching_message", logrus.LogInfo{"socket_id": record.SocketID, "payload": record.Raw()})
	record.Serializer.Dispatch(record)
}

func (record *Record) ensureEncoded() {
	if record.RawBytes == nil && record.Serializer != nil && record.Serializer.Logger() != nil {
		record.Serializer.Logger().ErrorLog("record_RawBytes_blank", nil, nil)
	}
}

// SignalsCount received per record_type from the vehicle
func (record *Record) SignalsCount() int {
	switch payload := record.protoMessage.(type) {
	case *protos.Payload:
		return len(payload.GetData())
	case *protos.VehicleAlerts:
		return len(payload.GetAlerts())
	default:
		return 0
	}
}

func (record *Record) applyProtoRecordTransforms() error {
	switch record.TxType {
	case "alerts":
		message := &protos.VehicleAlerts{}
		err := proto.Unmarshal(record.Payload(), message)
		if err != nil {
			return err
		}
		message.Vin = record.Vin
		transformTimestamp(message)
		record.PayloadBytes, err = proto.Marshal(message)
		record.protoMessage = message
		return err
	case "errors":
		message := &protos.VehicleErrors{}
		err := proto.Unmarshal(record.Payload(), message)
		if err != nil {
			return err
		}
		message.Vin = record.Vin
		record.PayloadBytes, err = proto.Marshal(message)
		record.protoMessage = message
		return err
	case "V":
		message := &protos.Payload{}
		err := proto.Unmarshal(record.Payload(), message)
		if err != nil {
			return err
		}
		message.Vin = record.Vin
		transformLocation(message)
		transformScientificNotation(message)
		transformLegacyAutomaticEmergencyBraking(message, record.DeviceClientVersion)
		record.PayloadBytes, err = proto.Marshal(message)
		record.protoMessage = message
		return err
	case "connectivity":
		message := &protos.VehicleConnectivity{}
		err := proto.Unmarshal(record.Payload(), message)
		if err != nil {
			return err
		}
		message.Vin = record.Vin
		record.PayloadBytes, err = proto.Marshal(message)
		record.protoMessage = message
		return err
	default:
		return nil
	}
}

func (record *Record) applyRecordTransforms() error {
	var err error
	if err = record.applyProtoRecordTransforms(); err != nil {
		return err
	}
	if !record.transmitDecodedRecords {
		return nil
	}
	record.PayloadBytes, err = record.toJSON()
	return err
}

// GetProtoMessage gets extracted protobuf message
func (record *Record) GetProtoMessage() proto.Message {
	return record.protoMessage
}

// ToJSON serializes the record to a JSON data in bytes
func (record *Record) toJSON() ([]byte, error) {
	return jsonOptions.Marshal(record.protoMessage)
}

// transformLocation does a best-effort attempt to convert the Location field to a proper protos.Location
// type if what we receive is a string that can be parsed. This should make the transition from strings to
// Locations easier to handle downstream.
func transformLocation(message *protos.Payload) {
	for _, datum := range message.Data {
		if datum.GetKey() == protos.Field_Location {
			if strVal := datum.GetValue().GetStringValue(); strVal != "" {
				if loc, err := ParseLocation(strVal); err == nil {
					datum.Value = &protos.Value{Value: &protos.Value_LocationValue{LocationValue: loc}}
				}
			}
			// There can be only one Field_Location Datum in the proto; abort once we've seen it.
			return
		}
	}
}

// transformLegacyAutomaticEmergencyBraking shifts AEB values from device
// client 1.3.0 onto the current enum. That client sends Unavailable,
// Standby, Enabled, Standstill, and Unknown as 0 through 4.
func transformLegacyAutomaticEmergencyBraking(message *protos.Payload, deviceClientVersion string) {
	if deviceClientVersion != "1.3.0" {
		return
	}
	for _, datum := range message.GetData() {
		if datum.GetKey() != protos.Field_AutomaticEmergencyBrakingState {
			continue
		}
		enumValue, ok := datum.GetValue().GetValue().(*protos.Value_AutomaticEmergencyBrakingStateValue)
		if !ok {
			continue
		}
		n := int32(enumValue.AutomaticEmergencyBrakingStateValue)
		if n < 0 || n > 4 {
			continue
		}
		enumValue.AutomaticEmergencyBrakingStateValue = protos.AutomaticEmergencyBrakingStateValue((n + 1) % 5)
	}
}

// transformScientificNotation fixes floating point values which are represented in scientific notation
// example: 1e-3 => 0.001
func transformScientificNotation(message *protos.Payload) {
	for _, datum := range message.Data {
		if strVal := datum.GetValue().GetStringValue(); strVal != "" {
			if scientificNotationFloatRegex.MatchString(strVal) {
				if floatVal, err := strconv.ParseFloat(strVal, 32); err == nil {
					datum.Value = &protos.Value{Value: &protos.Value_StringValue{StringValue: fmt.Sprintf("%.5f", floatVal)}}
				}
			}
		}
	}
}

// ParseLocation parses a location string (such as "(37.412374 N, 122.145867 W)") into a *proto.Location type.
func ParseLocation(s string) (*protos.LocationValue, error) {
	var lat, lon float64
	var latQ, lonQ string
	count, err := fmt.Sscanf(s, "(%f %1s, %f %1s)", &lat, &latQ, &lon, &lonQ)
	if err != nil {
		return nil, err
	}
	if count != 4 || !strings.Contains("NS", latQ) || !strings.Contains("EW", lonQ) {
		return nil, fmt.Errorf("invalid location format: %s", s)
	}
	if latQ == "S" {
		lat = -lat
	}
	if lonQ == "W" {
		lon = -lon
	}
	return &protos.LocationValue{
		Latitude:  lat,
		Longitude: lon,
	}, nil
}

func transformTimestamp(message *protos.VehicleAlerts) {
	for _, alert := range message.Alerts {
		alert.StartedAt = convertTimestamp(alert.StartedAt)
		alert.EndedAt = convertTimestamp(alert.EndedAt)
	}
}

func convertTimestamp(input *timestamppb.Timestamp) *timestamppb.Timestamp {
	if input == nil {
		return nil
	}
	if input.GetSeconds() < maxSecondsInDuration {
		return input
	}
	return timestamppb.New(time.UnixMilli(input.GetSeconds()))
}
