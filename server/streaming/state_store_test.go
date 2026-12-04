package streaming_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"

	"github.com/teslamotors/fleet-telemetry/config"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/metrics/adapter/noop"
	"github.com/teslamotors/fleet-telemetry/protos"
	"github.com/teslamotors/fleet-telemetry/server/airbrake"
	"github.com/teslamotors/fleet-telemetry/server/streaming"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

func vehicleRecord(vin string, fields ...*protos.Datum) *telemetry.Record {
	body, err := proto.Marshal(&protos.Payload{Vin: vin, Data: fields})
	Expect(err).NotTo(HaveOccurred())
	return &telemetry.Record{Vin: vin, TxType: "V", PayloadBytes: body}
}

func stringField(key protos.Field, value string) *protos.Datum {
	return &protos.Datum{
		Key:   key,
		Value: &protos.Value{Value: &protos.Value_StringValue{StringValue: value}},
	}
}

var _ = Describe("Vehicle field snapshot (#246)", func() {
	It("merges changed fields into a complete snapshot and reloads it after restart", func() {
		dir := GinkgoT().TempDir()
		store, err := streaming.NewStateStore(dir)
		Expect(err).NotTo(HaveOccurred())

		first := vehicleRecord("VIN1", stringField(protos.Field_Gear, "D"), stringField(protos.Field_ChargeState, "Charging"))
		store.Observe(first)
		Expect(first.DispatchSeq).To(Equal(uint64(1)))

		second := vehicleRecord("VIN1", stringField(protos.Field_Gear, "P"))
		store.Observe(second)
		Expect(second.DispatchSeq).To(Equal(uint64(2)))

		state, ok := store.Get("VIN1")
		Expect(ok).To(BeTrue())
		Expect(state.Seq).To(Equal(uint64(2)))
		Expect(state.Fields).To(HaveKey("Gear"))
		Expect(state.Fields).To(HaveKey("ChargeState"))
		Expect(string(state.Fields["Gear"])).To(ContainSubstring("P"))
		Expect(string(state.Fields["ChargeState"])).To(ContainSubstring("Charging"))

		reloaded, err := streaming.NewStateStore(dir)
		Expect(err).NotTo(HaveOccurred())
		again, ok := reloaded.Get("VIN1")
		Expect(ok).To(BeTrue())
		Expect(again.Seq).To(Equal(uint64(2)))
		Expect(again.Fields).To(HaveKey("ChargeState"))
		Expect(filepath.Base(dir)).NotTo(BeEmpty())
	})

	It("returns the stored snapshot from POST /resync when the vehicle is offline", func() {
		logger, _ := logrus.NoOpLogger()
		registry := streaming.NewSocketRegistry()
		conf := &config.Config{MetricCollector: noop.NewCollector()}
		_, server, err := streaming.InitServer(conf, airbrake.NewAirbrakeHandler(nil), map[string][]telemetry.Producer{}, logger, registry)
		Expect(err).NotTo(HaveOccurred())

		server.ObserveTelemetry(vehicleRecord("VIN1", stringField(protos.Field_Gear, "D"), stringField(protos.Field_ChargeState, "Charging")))

		req := httptest.NewRequest(http.MethodPost, "/resync", bytes.NewBufferString(`{"vin":"VIN1","fields":["Gear"]}`))
		rec := httptest.NewRecorder()
		server.HandleResync().ServeHTTP(rec, req)
		Expect(rec.Code).To(Equal(http.StatusOK))

		var resp streaming.ResyncResponse
		Expect(json.Unmarshal(rec.Body.Bytes(), &resp)).To(Succeed())
		Expect(resp.SocketsNotified).To(Equal(0))
		Expect(resp.FirmwareRefresh).To(Equal("offline"))
		Expect(resp.Seq).To(Equal(uint64(1)))
		Expect(resp.State).To(HaveKey("Gear"))
		Expect(resp.State).NotTo(HaveKey("ChargeState"))

		getReq := httptest.NewRequest(http.MethodGet, "/state?vin=VIN1", nil)
		getRec := httptest.NewRecorder()
		server.HandleState().ServeHTTP(getRec, getReq)
		Expect(getRec.Code).To(Equal(http.StatusOK))
		Expect(getRec.Body.String()).To(ContainSubstring("ChargeState"))
	})
})
