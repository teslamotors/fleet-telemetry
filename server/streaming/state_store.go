package streaming

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/teslamotors/fleet-telemetry/protos"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

// VehicleState is the latest value of every field received for one VIN.
// Fields that have not changed are kept, so a caller can read a complete
// picture after an outage instead of only the deltas that happened to be in flight.
type VehicleState struct {
	VIN       string                     `json:"vin"`
	Seq       uint64                     `json:"seq"`
	UpdatedAt time.Time                  `json:"updated_at"`
	Fields    map[string]json.RawMessage `json:"fields"`
}

// StateStore merges change-only vehicle payloads into per-VIN snapshots.
type StateStore struct {
	mu    sync.Mutex
	byVIN map[string]*VehicleState
	dir   string
}

// NewStateStore keeps snapshots in memory. When dir is set, each VIN is also
// written to dir/<vin>.json and reloaded on the next start.
func NewStateStore(dir string) (*StateStore, error) {
	store := &StateStore{
		byVIN: make(map[string]*VehicleState),
		dir:   dir,
	}
	if dir == "" {
		return store, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

// Observe folds a vehicle payload into the VIN snapshot and stamps record.DispatchSeq.
// Records that are not topic "V" are ignored.
func (s *StateStore) Observe(record *telemetry.Record) {
	if s == nil || record == nil || record.TxType != "V" || record.Vin == "" {
		return
	}
	payload := &protos.Payload{}
	if err := proto.Unmarshal(record.Payload(), payload); err != nil || len(payload.Data) == 0 {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	state, ok := s.byVIN[record.Vin]
	if !ok {
		state = &VehicleState{VIN: record.Vin, Fields: map[string]json.RawMessage{}}
		s.byVIN[record.Vin] = state
	}
	if state.Fields == nil {
		state.Fields = map[string]json.RawMessage{}
	}
	changed := false
	for _, datum := range payload.Data {
		if datum == nil || datum.Value == nil {
			continue
		}
		raw, err := protojson.Marshal(datum.Value)
		if err != nil {
			continue
		}
		state.Fields[datum.Key.String()] = raw
		changed = true
	}
	if !changed {
		return
	}
	state.Seq++
	state.UpdatedAt = time.Now().UTC()
	record.DispatchSeq = state.Seq
	if s.dir != "" {
		_ = s.saveLocked(state)
	}
}

// Get returns a copy of the snapshot for vin.
func (s *StateStore) Get(vin string) (VehicleState, bool) {
	if s == nil {
		return VehicleState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.byVIN[vin]
	if !ok {
		return VehicleState{}, false
	}
	return cloneVehicleState(state), true
}

func filterVehicleState(state VehicleState, fields []string) VehicleState {
	if len(fields) == 0 {
		return state
	}
	keep := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		keep[field] = struct{}{}
	}
	filtered := state
	filtered.Fields = map[string]json.RawMessage{}
	for name, value := range state.Fields {
		if _, ok := keep[name]; ok {
			filtered.Fields[name] = value
		}
	}
	return filtered
}

func cloneVehicleState(state *VehicleState) VehicleState {
	copyState := VehicleState{
		VIN:       state.VIN,
		Seq:       state.Seq,
		UpdatedAt: state.UpdatedAt,
		Fields:    make(map[string]json.RawMessage, len(state.Fields)),
	}
	for name, value := range state.Fields {
		copyState.Fields[name] = append(json.RawMessage(nil), value...)
	}
	return copyState
}

func (s *StateStore) load() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if err != nil {
			return err
		}
		var state VehicleState
		if err := json.Unmarshal(body, &state); err != nil {
			return err
		}
		if state.VIN == "" {
			continue
		}
		s.byVIN[state.VIN] = &state
	}
	return nil
}

func (s *StateStore) saveLocked(state *VehicleState) error {
	path, ok := snapshotPath(s.dir, state.VIN)
	if !ok {
		return nil
	}
	body, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func snapshotPath(dir, vin string) (string, bool) {
	if vin == "" || strings.ContainsAny(vin, `/\`) || vin != filepath.Base(vin) {
		return "", false
	}
	return filepath.Join(dir, vin+".json"), true
}
