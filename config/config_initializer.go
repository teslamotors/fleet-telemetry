package config

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/sirupsen/logrus/hooks/test"

	"github.com/teslamotors/fleet-telemetry/datastore/simple"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/metrics"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

var (
	maxVinsToTrack = 20
)

// LoadApplicationConfiguration loads the configuration from args and config files
func LoadApplicationConfiguration() (config *Config, logger *logrus.Logger, err error) {

	logger, err = logrus.NewBasicLogrusLogger("fleet-telemetry")
	if err != nil {
		return nil, nil, err
	}
	log.SetOutput(logger)

	configFilePath := loadConfigFlags()

	config, err = loadApplicationConfig(configFilePath)
	if err != nil {
		return nil, nil, err
	}

	config.configureLogger(logger)
	config.configureMetricsCollector(logger)
	return config, logger, nil
}

func loadApplicationConfig(configFilePath string) (*Config, error) {
	configFile, err := os.Open(configFilePath)
	if err != nil {
		return nil, err
	}

	config := &Config{
		LoggerConfig: &simple.Config{},
	}
	err = json.NewDecoder(configFile).Decode(&config)
	if err != nil {
		return nil, err
	}

	log, _ := test.NewNullLogger()
	logger, err := logrus.NewLogrusLogger("null_logger", map[string]interface{}{}, log.WithField("context", "metrics"))
	if err != nil {
		return nil, err
	}

	config.configureRateLimit()
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	config.MetricCollector = metrics.NewCollector(config.Monitoring, logger)
	config.AckChan = make(chan *telemetry.Record)
	return config, err
}

// configureRateLimit derives the window the telemetry server enforces from the
// documented message_interval_time field, which is expressed in seconds. Without this
// the limiter in server/streaming/socket.go is built with a zero interval and accepts
// every message, so an enabled rate limit never throttles anything.
func (c *Config) configureRateLimit() {
	if c.RateLimit == nil {
		return
	}
	interval := time.Duration(c.RateLimit.MessageInterval) * time.Second
	if interval <= 0 {
		interval = defaultRateLimitInterval
	}
	c.RateLimit.MessageIntervalTimeSecond = interval
}

func validateConfig(config *Config) error {
	if len(config.VinsToTrack()) > maxVinsToTrack {
		return fmt.Errorf("set the value of `vins_signal_tracking_enabled` less than %d unique vins", maxVinsToTrack)
	}
	return nil
}

func loadConfigFlags() string {
	applicationConfig := ""
	flag.StringVar(&applicationConfig, "config", "config.json", "application configuration file")

	flag.Parse()
	return applicationConfig
}
