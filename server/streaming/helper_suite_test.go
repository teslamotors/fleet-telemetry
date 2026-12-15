package streaming_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/teslamotors/fleet-telemetry/config"
	"github.com/teslamotors/fleet-telemetry/metrics/adapter/prometheus"
)

// Socket metrics are registered once, regardless of which spec runs first.
var testMetrics = prometheus.NewCollector()

func TestConfigs(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Service Suite Tests")
}

func CreateTestConfig() *config.Config {
	return &config.Config{MetricCollector: testMetrics}
}
