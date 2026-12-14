package telemetry

import (
	"sync"
	"time"

	"github.com/teslamotors/fleet-telemetry/protos"
)

// cameraObstructionAlerts maps the camera obstruction alert names reported by
// vehicles on the `alerts` topic to a short camera descriptor. These are the
// alerts raised when snow, frost, ice or dirt obscure a camera. See
// https://github.com/teslamotors/fleet-telemetry/issues/609
var cameraObstructionAlerts = map[string]string{
	"APP_w210_camObstrcted":            "generic",
	"APP_w304_lssCamBlockedStatus":     "lane_support",
	"APP_w423_cameraVisPopUpForward":   "forward",
	"APP_w463_selfDrivingCamObstrcted": "self_driving",
}

// CameraVisibilityAlert describes a camera obstruction alert currently
// reported for a vehicle. Per the VehicleAlert proto, an alert is active
// while ended_at is unset.
type CameraVisibilityAlert struct {
	Name string `json:"name"`
	// Camera identifies which camera (or camera group) is affected, derived
	// from the alert name.
	Camera string `json:"camera"`
	// StartedAt is the unix timestamp (seconds) when the obstruction was
	// reported, 0 if unknown.
	StartedAt int64 `json:"started_at,omitempty"`
}

// CameraVisibility is the latest camera obstruction/visibility status
// received for a vehicle while it was connected to this server.
type CameraVisibility struct {
	Vin string `json:"vin"`
	// Obstructed is true when at least one camera obstruction alert is
	// currently active for the vehicle.
	Obstructed bool `json:"obstructed"`
	// Status is "obstructed" or "clear".
	Status string `json:"status"`
	// Alerts lists the active camera obstruction alerts.
	Alerts []CameraVisibilityAlert `json:"alerts"`
	// UpdatedAt is the unix timestamp (seconds) when fleet-telemetry last
	// received an `alerts` record for this vehicle.
	UpdatedAt int64 `json:"updated_at"`
}

// CameraVisibilityTracker keeps the latest camera obstruction status per VIN
// from the `alerts` records streamed by vehicles.
type CameraVisibilityTracker struct {
	mu     sync.RWMutex
	perVin map[string]*CameraVisibility
}

// NewCameraVisibilityTracker creates an empty tracker.
func NewCameraVisibilityTracker() *CameraVisibilityTracker {
	return &CameraVisibilityTracker{perVin: make(map[string]*CameraVisibility)}
}

// Update applies an incoming VehicleAlerts record. Camera obstruction alerts
// without ended_at are marked active, alerts with ended_at clear the matching
// obstruction, and UpdatedAt is refreshed. Non-camera alerts are ignored.
func (t *CameraVisibilityTracker) Update(alerts *protos.VehicleAlerts, receivedAt int64) {
	if t == nil || alerts == nil || alerts.Vin == "" {
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	status, ok := t.perVin[alerts.Vin]
	if !ok {
		status = &CameraVisibility{Vin: alerts.Vin, Alerts: []CameraVisibilityAlert{}}
		t.perVin[alerts.Vin] = status
	}

	for _, alert := range alerts.Alerts {
		camera, isCameraAlert := cameraObstructionAlerts[alert.GetName()]
		if !isCameraAlert {
			continue
		}

		if alert.GetEndedAt() != nil {
			// Obstruction cleared: drop the alert from the active list.
			active := status.Alerts[:0]
			for _, existing := range status.Alerts {
				if existing.Name != alert.GetName() {
					active = append(active, existing)
				}
			}
			status.Alerts = active
			continue
		}

		duplicate := false
		for _, existing := range status.Alerts {
			if existing.Name == alert.GetName() {
				duplicate = true
				break
			}
		}
		if !duplicate {
			var startedAt int64
			if alert.GetStartedAt() != nil {
				startedAt = alert.GetStartedAt().AsTime().Unix()
			}
			status.Alerts = append(status.Alerts, CameraVisibilityAlert{
				Name:      alert.GetName(),
				Camera:    camera,
				StartedAt: startedAt,
			})
		}
	}

	status.Obstructed = len(status.Alerts) > 0
	if status.Obstructed {
		status.Status = "obstructed"
	} else {
		status.Status = "clear"
	}
	switch {
	case receivedAt > 1e12: // milliseconds
		status.UpdatedAt = receivedAt / 1000
	case receivedAt > 0:
		status.UpdatedAt = receivedAt
	default:
		status.UpdatedAt = time.Now().Unix()
	}
}

// Get returns the latest known status for a VIN.
func (t *CameraVisibilityTracker) Get(vin string) (CameraVisibility, bool) {
	if t == nil {
		return CameraVisibility{}, false
	}

	t.mu.RLock()
	defer t.mu.RUnlock()

	status, ok := t.perVin[vin]
	if !ok {
		return CameraVisibility{}, false
	}

	// Copy so callers can't mutate the tracked state.
	return copyVisibility(status), true
}

// All returns a copy of the tracked status for every VIN.
func (t *CameraVisibilityTracker) All() map[string]CameraVisibility {
	result := make(map[string]CameraVisibility)
	if t == nil {
		return result
	}

	t.mu.RLock()
	defer t.mu.RUnlock()

	for vin, status := range t.perVin {
		result[vin] = copyVisibility(status)
	}
	return result
}

func copyVisibility(status *CameraVisibility) CameraVisibility {
	result := *status
	alerts := make([]CameraVisibilityAlert, len(status.Alerts))
	copy(alerts, status.Alerts)
	result.Alerts = alerts
	return result
}

// TrackCameraVisibility records camera obstruction alerts carried by an
// incoming `alerts` record. It is a no-op for other record types.
func TrackCameraVisibility(record *Record) {
	if record == nil || record.TxType != "alerts" {
		return
	}

	alerts, ok := record.GetProtoMessage().(*protos.VehicleAlerts)
	if !ok {
		return
	}

	defaultCameraVisibility.Update(alerts, record.ReceivedTimestamp)
}

// CameraVisibilityFor returns the latest camera visibility status known for a
// VIN on this server.
func CameraVisibilityFor(vin string) (CameraVisibility, bool) {
	return defaultCameraVisibility.Get(vin)
}

// AllCameraVisibilities returns the latest camera visibility status for every
// vehicle seen by this server, keyed by VIN.
func AllCameraVisibilities() map[string]CameraVisibility {
	return defaultCameraVisibility.All()
}

// ResetCameraVisibility clears all tracked camera visibility state. It is
// intended for tests.
func ResetCameraVisibility() {
	defaultCameraVisibility = NewCameraVisibilityTracker()
}

// defaultCameraVisibility is shared process-wide: fleet-telemetry runs as a
// single server process and vehicles report alerts on whatever socket they
// happen to be connected to.
var defaultCameraVisibility = NewCameraVisibilityTracker()
