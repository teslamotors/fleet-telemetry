package config

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed" //Used for default CAs
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"cloud.google.com/go/pubsub"
	githubairbrake "github.com/airbrake/gobrake/v5"

	confluent "github.com/confluentinc/confluent-kafka-go/v2/kafka"
	goredis "github.com/redis/go-redis/v9"
	githublogrus "github.com/sirupsen/logrus"

	"github.com/teslamotors/fleet-telemetry/datastore/googlepubsub"
	"github.com/teslamotors/fleet-telemetry/datastore/kafka"
	"github.com/teslamotors/fleet-telemetry/datastore/kinesis"
	"github.com/teslamotors/fleet-telemetry/datastore/mqtt"
	redisdatastore "github.com/teslamotors/fleet-telemetry/datastore/redis"
	"github.com/teslamotors/fleet-telemetry/datastore/simple"
	"github.com/teslamotors/fleet-telemetry/datastore/zmq"
	logrus "github.com/teslamotors/fleet-telemetry/logger"
	"github.com/teslamotors/fleet-telemetry/metrics"
	"github.com/teslamotors/fleet-telemetry/server/airbrake"
	"github.com/teslamotors/fleet-telemetry/telemetry"
)

const (
	airbrakeProjectKeyEnv = "AIRBRAKE_PROJECT_KEY"
)

// Config object for server
type Config struct {
	// Host is the telemetry server hostname
	Host string `json:"host,omitempty"`

	// Port is the telemetry server port
	Port int `json:"port,omitempty"`

	// Status Port is used to check whether service is live or not
	StatusPort int `json:"status_port,omitempty"`

	// TLS contains certificates & CA info for the webserver
	TLS *TLS `json:"tls,omitempty"`

	// UseDefaultEngCA overrides default CA to eng
	UseDefaultEngCA bool `json:"use_default_eng_ca"`

	// TrustedProxy lets the server run behind a reverse proxy that terminates mTLS and
	// forwards the vehicle's client certificate in an HTTP header. Disabled by default.
	TrustedProxy *TrustedProxy `json:"trusted_proxy,omitempty"`

	// RateLimit is a configuration for the ratelimit
	RateLimit *RateLimit `json:"rate_limit,omitempty"`

	// ReliableAckSources is a mapping of record types to a dispatcher that will be used for reliable ack
	ReliableAckSources map[string]telemetry.Dispatcher `json:"reliable_ack_sources,omitempty"`

	// Kafka is a configuration for the standard librdkafka configuration properties
	// seen here: https://raw.githubusercontent.com/confluentinc/librdkafka/master/CONFIGURATION.md
	// we extract the "topic" key as the default topic for the producer
	Kafka *confluent.ConfigMap `json:"kafka,omitempty"`

	// Kinesis is a configuration for AWS Kinesis
	Kinesis *Kinesis `json:"kinesis,omitempty"`

	// Pubsub is a configuration for the Google Pubsub
	Pubsub *Pubsub `json:"pubsub,omitempty"`

	// ZMQ configures a zeromq socket
	ZMQ *zmq.Config `json:"zmq,omitempty"`

	// Redis configures a Redis pub/sub producer
	Redis *Redis `json:"redis,omitempty"`

	// Namespace defines a prefix for the kafka/pubsub topic
	Namespace string `json:"namespace,omitempty"`

	// Monitoring defines information for metrics
	Monitoring *metrics.MonitoringConfig `json:"monitoring,omitempty"`

	// LoggerConfig configures the simple logger
	LoggerConfig *simple.Config `json:"logger,omitempty"`

	// LogLevel set the log-level
	LogLevel string `json:"log_level,omitempty"`

	// JSONLogEnable if true log in json format
	JSONLogEnable bool `json:"json_log_enable,omitempty"`

	// Records is a mapping of topics (records type) to a reference dispatch implementation (i,e: kafka)
	Records map[string][]telemetry.Dispatcher `json:"records,omitempty"`

	// TransmitDecodedRecords if true decodes proto message before dispatching it to supported datastores
	// when vehicle configuration has prefer_typed set to true, enum fields will have a prefix
	TransmitDecodedRecords bool `json:"transmit_decoded_records,omitempty"`

	VinsSignalTrackingEnabled []string `json:"vins_signal_tracking_enabled"`

	// MetricCollector collects metrics for the application
	MetricCollector metrics.MetricCollector

	// AckChan is a channel used to push acknowledgment from the datastore to connected clients
	AckChan chan (*telemetry.Record)

	// Airbrake config
	Airbrake *Airbrake

	// MQTT config
	MQTT *mqtt.Config `json:"mqtt,omitempty"`
}

// Airbrake config
type Airbrake struct {
	Host        string `json:"host"`
	ProjectKey  string `json:"project_key"`
	Environment string `json:"environment"`
	ProjectID   int64  `json:"project_id"`

	TLS *TLS `json:"tls" yaml:"tls"`
}

// RateLimit config for the service to handle ratelimiting incoming requests
type RateLimit struct {
	// MessageRateLimiterEnabled skip messages if it exceeds the limit
	Enabled bool `json:"enabled,omitempty"`

	// MessageLimit is a rate limiting of the number of messages per client
	MessageLimit int `json:"message_limit,omitempty"`

	// MessageInterval is the rate limit time interval
	MessageInterval int `json:"message_interval_time,omitempty"`

	// MessageIntervalTimeSecond is the rate limit time interval as a duration in second
	MessageIntervalTimeSecond time.Duration
}

// Pubsub config for the Google pubsub
type Pubsub struct {
	// GCP Project ID
	ProjectID string `json:"gcp_project_id,omitempty"`

	Publisher *pubsub.Client
}

// Kinesis is a configuration for aws Kinesis.
type Kinesis struct {
	MaxRetries   *int              `json:"max_retries,omitempty"`
	OverrideHost string            `json:"override_host"`
	Streams      map[string]string `json:"streams,omitempty"`
}

// Redis is a configuration for the Redis pub/sub producer.
type Redis struct {
	Addrs                 []string      `json:"addrs"`
	Username              string        `json:"username,omitempty"`
	Password              string        `json:"password,omitempty"`
	DB                    int           `json:"db,omitempty"`
	TLS                   *TLS          `json:"tls,omitempty"`
	OverrideTLSServerName bool          `json:"override_tls_server_name,omitempty"`
	Pool                  *RedisPool    `json:"pool,omitempty"`
	PublishTimeout        time.Duration `json:"publish_timeout,omitempty"`
	ClusterMode           bool          `json:"cluster_mode,omitempty"`

	// PublishVINTopics, when true, always publishes on the VIN set-key
	// channel.
	PublishVINTopics bool `json:"publish_vin_topics,omitempty"`

	// SubscriberSetPrefix names the per-VIN sorted set of subscriber channels
	// (<prefix>_<namespace>_<txtype>_{<vin>}). When empty, the sorted set is not
	// consulted and records route only via the VIN channel if set.
	SubscriberSetPrefix string `json:"subscriber_set_prefix,omitempty"`
}

// RedisPool configures the Redis connection pool. Zero values use go-redis defaults.
type RedisPool struct {
	PoolSize        int           `json:"pool_size,omitempty"`
	MinIdleConns    int           `json:"min_idle_conns,omitempty"`
	MaxIdleConns    int           `json:"max_idle_conns,omitempty"`
	MaxActiveConns  int           `json:"max_active_conns,omitempty"`
	ReadTimeout     time.Duration `json:"read_timeout,omitempty"`
	WriteTimeout    time.Duration `json:"write_timeout,omitempty"`
	PoolTimeout     time.Duration `json:"pool_timeout,omitempty"`
	ConnMaxIdleTime time.Duration `json:"conn_max_idle_time,omitempty"`
	ConnMaxLifetime time.Duration `json:"conn_max_lifetime,omitempty"`
}

func (r *Redis) options() (*goredis.UniversalOptions, error) {
	tlsConfig, err := r.TLS.ClientTLSConfig()
	if err != nil {
		return nil, err
	}
	if r.OverrideTLSServerName && tlsConfig != nil {
		tlsConfig.ServerName = r.getServerName()
	}
	password := r.Password
	if envPassword := os.Getenv("REDIS_PASSWORD"); envPassword != "" {
		password = envPassword
	}

	options := &goredis.UniversalOptions{
		Addrs:     r.Addrs,
		Username:  r.Username,
		Password:  password,
		DB:        r.DB,
		TLSConfig: tlsConfig,
	}
	if r.ClusterMode {
		options.IsClusterMode = true
	}
	if r.Pool != nil {
		options.PoolSize = r.Pool.PoolSize
		options.MinIdleConns = r.Pool.MinIdleConns
		options.MaxIdleConns = r.Pool.MaxIdleConns
		options.MaxActiveConns = r.Pool.MaxActiveConns
		options.PoolTimeout = r.Pool.PoolTimeout
		options.ReadTimeout = r.Pool.ReadTimeout
		options.WriteTimeout = r.Pool.WriteTimeout
		options.ConnMaxIdleTime = r.Pool.ConnMaxIdleTime
		options.ConnMaxLifetime = r.Pool.ConnMaxLifetime
	}
	return options, nil
}

func (r *Redis) getServerName() string {
	if len(r.Addrs) == 0 {
		return ""
	}

	addr := r.Addrs[0]
	// A scheme-qualified addr (e.g. rediss://host:6379) parses cleanly here.
	if parsedURL, err := url.Parse(addr); err == nil && parsedURL.Hostname() != "" {
		return parsedURL.Hostname()
	}
	// A bare host:port (the common case) is mis-parsed by url.Parse as
	// scheme:opaque, so strip the port directly.
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

//go:embed files/eng_ca.crt
var defaultEngCA []byte

//go:embed files/prod_ca.crt
var defaultProdCA []byte

// TLS config
type TLS struct {
	CAFile     string `json:"ca_file"`
	ServerCert string `json:"server_cert"`
	ServerKey  string `json:"server_key"`
}

// ClientTLSConfig builds a client-side *tls.Config from an optional cert pair
// (mutual TLS) and CA file (server verification). A nil receiver yields a nil
// config so callers can treat "no TLS" uniformly.
func (t *TLS) ClientTLSConfig() (*tls.Config, error) {
	if t == nil {
		return nil, nil
	}
	tlsConfig := &tls.Config{}
	if t.ServerCert != "" && t.ServerKey != "" {
		cert, err := tls.LoadX509KeyPair(t.ServerCert, t.ServerKey)
		if err != nil {
			return nil, fmt.Errorf("can't properly load cert pair (%s, %s): %s", t.ServerCert, t.ServerKey, err.Error())
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}

	if t.CAFile != "" {
		caCert, err := os.ReadFile(t.CAFile)
		if err != nil {
			return nil, fmt.Errorf("can't properly load ca cert (%s): %s", t.CAFile, err.Error())
		}
		caCertPool := x509.NewCertPool()
		caCertPool.AppendCertsFromPEM(caCert)
		tlsConfig.RootCAs = caCertPool
	}

	return tlsConfig, nil
}

// AirbrakeTLSConfig return the TLS config needed for connecting with airbrake server
func (c *Config) AirbrakeTLSConfig() (*tls.Config, error) {
	return c.Airbrake.TLS.ClientTLSConfig()
}

// VinsToTrack to track incoming signals in promemetheus
func (c *Config) VinsToTrack() map[string]struct{} {
	output := make(map[string]struct{}, 0)
	if len(c.VinsSignalTrackingEnabled) == 0 {
		return output
	}
	for _, vin := range c.VinsSignalTrackingEnabled {
		output[vin] = struct{}{}
	}
	return output
}

// TrustedProxy configures reading the vehicle client certificate from a header set by a
// reverse proxy that terminates mTLS, instead of from the server's own TLS handshake.
type TrustedProxy struct {
	// Enabled turns on proxy mode. It is off by default.
	Enabled bool `json:"enabled"`

	// ClientCertHeader is the header holding the client certificate chain, leaf first.
	// Accepted encodings: PEM (raw or URL-encoded, e.g. nginx $ssl_client_escaped_cert)
	// or comma-separated base64 DER (e.g. Caddy {http.request.tls.client.certificate_der_base64},
	// Traefik X-Forwarded-Tls-Client-Cert). Defaults to DefaultClientCertHeader.
	ClientCertHeader string `json:"client_cert_header,omitempty"`

	// AllowedCIDRs lists the source networks the proxy connects from. Requests from any
	// other address are rejected. Defaults to loopback only.
	AllowedCIDRs []string `json:"allowed_cidrs,omitempty"`
}

// DefaultClientCertHeader is the default header for TrustedProxy.ClientCertHeader
const DefaultClientCertHeader = "X-Client-Cert"

var defaultTrustedProxyCIDRs = []string{"127.0.0.1/32", "::1/128"}

// TrustedProxyEnabled reports whether the server reads client certificates from a proxy header
func (c *Config) TrustedProxyEnabled() bool {
	return c.TrustedProxy != nil && c.TrustedProxy.Enabled
}

// Header returns the configured client certificate header, or the default
func (t *TrustedProxy) Header() string {
	if t.ClientCertHeader == "" {
		return DefaultClientCertHeader
	}
	return t.ClientCertHeader
}

// Networks parses AllowedCIDRs (or the loopback default)
func (t *TrustedProxy) Networks() ([]*net.IPNet, error) {
	cidrs := t.AllowedCIDRs
	if len(cidrs) == 0 {
		cidrs = defaultTrustedProxyCIDRs
	}
	networks := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			return nil, fmt.Errorf("trusted_proxy: invalid allowed_cidrs entry %q: %v", cidr, err)
		}
		networks = append(networks, network)
	}
	return networks, nil
}

// ServesTLS reports whether the telemetry server listens with TLS. Without trusted_proxy
// it always does (mTLS). With trusted_proxy it does only when a server cert and key are set;
// otherwise it serves plain HTTP for the proxy.
func (c *Config) ServesTLS() bool {
	if !c.TrustedProxyEnabled() {
		return true
	}
	return c.TLS != nil && c.TLS.ServerCert != "" && c.TLS.ServerKey != ""
}

// ClientCAPool returns the pool used to verify vehicle client certificates: the default
// prod (or eng) CA plus the optional tls.ca_file
func (c *Config) ClientCAPool(logger *logrus.Logger) (*x509.CertPool, error) {
	var caFileBytes []byte
	var caEnv string
	if c.UseDefaultEngCA {
		caEnv = "eng"
		caFileBytes = make([]byte, len(defaultEngCA))
		copy(caFileBytes, defaultEngCA)
	} else {
		caEnv = "prod"
		caFileBytes = make([]byte, len(defaultProdCA))
		copy(caFileBytes, defaultProdCA)
	}
	caCertPool := x509.NewCertPool()
	ok := caCertPool.AppendCertsFromPEM(caFileBytes)
	if !ok {
		return nil, fmt.Errorf("tls ca not properly loaded for %s environment", caEnv)
	}
	if c.TLS != nil && c.TLS.CAFile != "" {
		customCaFileBytes, err := os.ReadFile(c.TLS.CAFile)
		if err != nil {
			return nil, err
		}
		ok := caCertPool.AppendCertsFromPEM(customCaFileBytes)
		if !ok {
			return nil, fmt.Errorf("custom ca not properly loaded: %s", c.TLS.CAFile)
		}
		logger.ActivityLog("custom_ca_file_appened", logrus.LogInfo{"ca_file_path": c.TLS.CAFile})
	}
	return caCertPool, nil
}

// ExtractServiceTLSConfig return the TLS config needed for stating the mTLS Server.
// With trusted_proxy enabled it returns nil when the server should serve plain HTTP, or a
// config that only requests (never verifies) client certificates, so that a vehicle
// connecting directly can be detected and rejected.
func (c *Config) ExtractServiceTLSConfig(logger *logrus.Logger) (*tls.Config, error) {
	if c.TrustedProxyEnabled() {
		if !c.ServesTLS() {
			return nil, nil
		}
		return &tls.Config{ClientAuth: tls.RequestClientCert}, nil
	}

	if c.TLS == nil {
		return nil, errors.New("tls config is empty - telemetry server is mTLS only, make sure to provide certificates in the config")
	}

	caCertPool, err := c.ClientCAPool(logger)
	if err != nil {
		return nil, err
	}

	return &tls.Config{
		ClientCAs:  caCertPool,
		ClientAuth: tls.RequireAndVerifyClientCert,
	}, nil
}

func (c *Config) configureLogger(logger *logrus.Logger) {
	level, err := githublogrus.ParseLevel(c.LogLevel)
	if err != nil {
		logger.ErrorLog("invalid_level", err, nil)
	} else {
		githublogrus.SetLevel(level)
	}
	logger.SetJSONFormatter(c.JSONLogEnable)
}

func (c *Config) configureMetricsCollector(logger *logrus.Logger) {
	c.MetricCollector = metrics.NewCollector(c.Monitoring, logger)
}

func (c *Config) prometheusEnabled() bool {
	if c.Monitoring != nil && c.Monitoring.PrometheusMetricsPort > 0 {
		return true
	}
	return false
}

// ConfigureProducers validates and establishes connections to the producers (kafka/pubsub/logger)
func (c *Config) ConfigureProducers(airbrakeHandler *airbrake.Handler, logger *logrus.Logger, test bool) (map[telemetry.Dispatcher]telemetry.Producer, map[string][]telemetry.Producer, error) {
	var pubsubTxTypes []string
	reliableAckSources, err := c.configureReliableAckSources()
	if err != nil {
		return nil, nil, err
	}

	producers := make(map[telemetry.Dispatcher]telemetry.Producer)
	producers[telemetry.Logger] = simple.NewProtoLogger(c.LoggerConfig, logger)

	requiredDispatchers := make(map[telemetry.Dispatcher][]string)
	for recordName, dispatchRules := range c.Records {
		for _, dispatchRule := range dispatchRules {
			requiredDispatchers[dispatchRule] = append(requiredDispatchers[dispatchRule], recordName)
		}
	}

	if _, ok := requiredDispatchers[telemetry.Kafka]; ok {
		if c.Kafka == nil {
			return nil, nil, errors.New("expected Kafka to be configured")
		}
		convertKafkaConfig(c.Kafka)
		kafkaProducer, err := kafka.NewProducer(c.Kafka, c.Namespace, c.prometheusEnabled(), c.MetricCollector, airbrakeHandler, c.AckChan, reliableAckSources[telemetry.Kafka], logger)
		if err != nil {
			return nil, nil, err
		}
		producers[telemetry.Kafka] = kafkaProducer
	}

	if _, ok := requiredDispatchers[telemetry.Pubsub]; ok {
		if c.Pubsub == nil {
			return nil, nil, errors.New("expected Pubsub to be configured")
		}
		googleProducer, err := googlepubsub.NewProducer(c.prometheusEnabled(), c.Pubsub.ProjectID, c.Namespace, c.MetricCollector, airbrakeHandler, c.AckChan, reliableAckSources[telemetry.Pubsub], logger)
		if err != nil {
			return nil, nil, err
		}
		producers[telemetry.Pubsub] = googleProducer
	}

	if recordNames, ok := requiredDispatchers[telemetry.Kinesis]; ok {
		if c.Kinesis == nil {
			return nil, nil, errors.New("expected Kinesis to be configured")
		}
		maxRetries := 1
		if c.Kinesis.MaxRetries != nil {
			maxRetries = *c.Kinesis.MaxRetries
		}
		streamMapping := c.CreateKinesisStreamMapping(recordNames)
		kinesis, err := kinesis.NewProducer(maxRetries, streamMapping, c.Kinesis.OverrideHost, c.prometheusEnabled(), c.MetricCollector, airbrakeHandler, c.AckChan, reliableAckSources[telemetry.Kinesis], logger)
		if err != nil {
			return nil, nil, err
		}
		producers[telemetry.Kinesis] = kinesis
	}

	if _, ok := requiredDispatchers[telemetry.ZMQ]; ok {
		if c.ZMQ == nil {
			return nil, nil, errors.New("expected ZMQ to be configured")
		}
		zmqProducer, err := zmq.NewProducer(context.Background(), c.ZMQ, c.MetricCollector, c.Namespace, airbrakeHandler, c.AckChan, reliableAckSources[telemetry.ZMQ], logger)
		if err != nil {
			return nil, nil, err
		}
		producers[telemetry.ZMQ] = zmqProducer
	}

	if _, ok := requiredDispatchers[telemetry.MQTT]; ok {
		if c.MQTT == nil {
			return nil, nil, errors.New("expected MQTT to be configured")
		}
		mqttProducer, err := mqtt.NewProducer(context.Background(), c.MQTT, c.MetricCollector, c.Namespace, airbrakeHandler, c.AckChan, reliableAckSources[telemetry.MQTT], logger)
		if err != nil {
			return nil, nil, err
		}
		producers[telemetry.MQTT] = mqttProducer
	}

	if _, ok := requiredDispatchers[telemetry.Redis]; ok {
		if c.Redis == nil {
			return nil, nil, errors.New("expected Redis to be configured")
		}
		options, err := c.Redis.options()
		if err != nil {
			return nil, nil, err
		}
		redisProducer, err := redisdatastore.NewProducer(options, c.Redis.PublishTimeout, c.Redis.PublishVINTopics, c.Redis.SubscriberSetPrefix, c.Namespace, c.prometheusEnabled(), c.MetricCollector, airbrakeHandler, c.AckChan, reliableAckSources[telemetry.Redis], logger)
		if err != nil {
			return nil, nil, err
		}
		producers[telemetry.Redis] = redisProducer
	}

	dispatchProducerRules := make(map[string][]telemetry.Producer)
	for recordName, dispatchRules := range c.Records {
		var dispatchFuncs []telemetry.Producer
		for _, dispatchRule := range dispatchRules {
			if dispatchRule == telemetry.Pubsub {
				pubsubTxTypes = append(pubsubTxTypes, recordName)
			}
			dispatchFuncs = append(dispatchFuncs, producers[dispatchRule])
		}
		dispatchProducerRules[recordName] = dispatchFuncs

		if len(dispatchProducerRules[recordName]) == 0 {
			return nil, nil, fmt.Errorf("unknown_dispatch_rule record: %v, dispatchRule:%v", recordName, dispatchRules)
		}
	}

	if !test && len(pubsubTxTypes) > 0 {
		if err := producers[telemetry.Pubsub].(*googlepubsub.Producer).ProvisionTopics(pubsubTxTypes); err != nil {
			return nil, nil, err
		}
	}
	if !test && producers[telemetry.MQTT] != nil {
		if err := producers[telemetry.MQTT].(*mqtt.Producer).Connect(); err != nil {
			return nil, nil, err
		}
	}

	return producers, dispatchProducerRules, nil
}

func (c *Config) configureReliableAckSources() (map[telemetry.Dispatcher]map[string]interface{}, error) {
	reliableAckSources := make(map[telemetry.Dispatcher]map[string]interface{}, 0)
	for txType, dispatchRule := range c.ReliableAckSources {
		if txType == "connectivity" {
			return nil, fmt.Errorf("reliable ack not needed for txType: %s", txType)
		}
		if dispatchRule == telemetry.Logger {
			return nil, fmt.Errorf("logger cannot be configured as reliable ack for record: %s", txType)
		}
		dispatchers, ok := c.Records[txType]
		if !ok {
			return nil, fmt.Errorf("%s cannot be configured as reliable ack for record: %s since no record mapping exists", dispatchRule, txType)
		}
		dispatchRuleFound := false
		validDispatchers := parseValidDispatchers(dispatchers)
		for _, dispatcher := range validDispatchers {
			if dispatcher == dispatchRule {
				dispatchRuleFound = true
				if _, ok := reliableAckSources[dispatchRule]; !ok {
					reliableAckSources[dispatchRule] = make(map[string]interface{}, 1)
				}
				reliableAckSources[dispatchRule][txType] = true
				break
			}
		}
		if !dispatchRuleFound {
			return nil, fmt.Errorf("%s cannot be configured as reliable ack for record: %s. Valid datastores configured %v", dispatchRule, txType, validDispatchers)
		}
	}
	return reliableAckSources, nil
}

// parseValidDispatchers removes no-op dispatcher from the input i.e. Logger
func parseValidDispatchers(input []telemetry.Dispatcher) []telemetry.Dispatcher {
	var result []telemetry.Dispatcher
	for _, v := range input {
		if v != telemetry.Logger {
			result = append(result, v)
		}
	}
	return result
}

// convertKafkaConfig will prioritize int over float
// see: https://github.com/confluentinc/confluent-kafka-go/blob/cde2827bc49655eca0f9ce3fc1cda13cb6cdabc9/kafka/config.go#L108-L125
func convertKafkaConfig(input *confluent.ConfigMap) {
	for key, val := range *input {
		if i, ok := val.(float64); ok {
			(*input)[key] = int(i)
		}
	}
}

// CreateKinesisStreamMapping uses the config, overrides with ENV variable names, and finally falls back to namespace based names
func (c *Config) CreateKinesisStreamMapping(recordNames []string) map[string]string {
	streamMapping := make(map[string]string)
	for _, recordName := range recordNames {
		if c.Kinesis != nil {
			streamMapping[recordName] = c.Kinesis.Streams[recordName]
		}
		envVarStreamName := os.Getenv(fmt.Sprintf("KINESIS_STREAM_%s", strings.ToUpper(recordName)))
		if envVarStreamName != "" {
			streamMapping[recordName] = envVarStreamName
		}
		if streamMapping[recordName] == "" {
			streamMapping[recordName] = telemetry.BuildTopicName(c.Namespace, recordName)
		}
	}
	return streamMapping
}

// CreateAirbrakeNotifier intializes an airbrake notifier with standard configs
func (c *Config) CreateAirbrakeNotifier(logger *logrus.Logger) (*githubairbrake.Notifier, *githubairbrake.NotifierOptions, error) {
	if c.Airbrake == nil {
		return nil, nil, nil
	}
	tlsConfig, err := c.AirbrakeTLSConfig()
	if err != nil {
		return nil, nil, err
	}
	transport := &http.Transport{
		TLSClientConfig: tlsConfig,
	}
	httpClient := &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
	}
	errbitHost := c.Airbrake.Host
	projectKey, ok := os.LookupEnv(airbrakeProjectKeyEnv)
	logInfo := logrus.LogInfo{}
	if ok {
		logInfo["source"] = "environment_variable"
		logInfo["env_key"] = airbrakeProjectKeyEnv

	} else {
		projectKey = c.Airbrake.ProjectKey
		logInfo["source"] = "config_file"
	}
	logger.ActivityLog("airbrake_configured", logInfo)
	options := &githubairbrake.NotifierOptions{
		Host:                errbitHost,
		RemoteConfigHost:    errbitHost,
		DisableRemoteConfig: true,
		APMHost:             errbitHost,
		DisableAPM:          true,
		ProjectId:           c.Airbrake.ProjectID,
		ProjectKey:          projectKey,
		Environment:         c.Airbrake.Environment,
		HTTPClient:          httpClient,
	}
	return githubairbrake.NewNotifierWithOptions(options), options, nil
}
