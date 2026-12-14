package monitoring

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/teslamotors/fleet-telemetry/config"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/server/airbrake"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

type statusServer struct {
	logger *logrus.Logger
}

// Status API
func (s *statusServer) Status() func(w http.ResponseWriter, _ *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}
}

// CameraVisibility API exposes the latest camera obstruction / visibility
// status tracked from `alerts` records, so a pre-departure script can ask
// whether cameras are blocked by snow, frost or ice while the vehicle is
// still parked. See https://github.com/teslamotors/fleet-telemetry/issues/609
//
//	GET /camera_status?vin=<VIN>  -> status for one vehicle (404 if unknown)
//	GET /camera_status           -> status for every vehicle seen by this server
func (s *statusServer) CameraVisibility(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if vin := r.URL.Query().Get("vin"); vin != "" {
		status, ok := telemetry.CameraVisibilityFor(vin)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, "{\"error\":\"no camera status for vin %s\"}\n", vin)
			return
		}
		if err := json.NewEncoder(w).Encode(status); err != nil {
			s.logger.ErrorLog("camera_status_encode_error", err, nil)
		}
		return
	}

	if err := json.NewEncoder(w).Encode(telemetry.AllCameraVisibilities()); err != nil {
		s.logger.ErrorLog("camera_status_encode_error", err, nil)
	}
}

// StartStatusServer initializes the status server on http
func StartStatusServer(config *config.Config, logger *logrus.Logger, airbrakeHandler *airbrake.Handler) {
	statusServer := &statusServer{logger: logger}
	mux := http.NewServeMux()
	mux.Handle("/status", airbrakeHandler.WithReporting(http.HandlerFunc(statusServer.Status())))
	mux.Handle("/camera_status", airbrakeHandler.WithReporting(http.HandlerFunc(statusServer.CameraVisibility)))
	go func() {
		if err := http.ListenAndServe(fmt.Sprintf(":%d", config.StatusPort), mux); err != nil {
			logger.ErrorLog("status", err, nil)
		}
	}()
	logger.ActivityLog("status_server_configured", nil)
}
