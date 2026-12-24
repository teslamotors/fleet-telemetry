package main

import (
	"flag"
	"fmt"
	"os"
	"time"
)

func main() {
	var (
		genCerts = flag.Bool("gen-certs", false, "generate a dev CA, server cert and vehicle cert, then exit")
		dir      = flag.String("dir", "./dev-certs", "directory for generated certificates")
		host     = flag.String("host", "127.0.0.1", "fleet-telemetry host")
		port     = flag.Int("port", 4443, "fleet-telemetry port")
		vin      = flag.String("vin", "5YJ3E1EA7KF000001", "vehicle identification number used as the client cert CN")
		count    = flag.Int("count", 5, "number of telemetry records to send")
		interval = flag.Duration("interval", time.Second, "delay between records")
		topic    = flag.String("topic", "V", "record topic, V is vehicle data")
		ca       = flag.String("ca", "", "CA certificate path (default <dir>/ca.pem)")
		cert     = flag.String("cert", "", "client certificate path (default <dir>/vehicle.pem)")
		key      = flag.String("key", "", "client key path (default <dir>/vehicle-key.pem)")
	)
	flag.Parse()

	if *genCerts {
		if _, err := GenerateDevCerts(*dir, *vin); err != nil {
			fmt.Fprintf(os.Stderr, "gen-certs: %v\n", err)
			os.Exit(1)
		}
		return
	}

	caFile, certFile, keyFile := *ca, *cert, *key
	if caFile == "" {
		caFile = *dir + "/ca.pem"
	}
	if certFile == "" {
		certFile = *dir + "/vehicle.pem"
	}
	if keyFile == "" {
		keyFile = *dir + "/vehicle-key.pem"
	}

	cfg := SimConfig{
		Host:     *host,
		Port:     *port,
		CAFile:   caFile,
		CertFile: certFile,
		KeyFile:  keyFile,
		VIN:      *vin,
		Count:    *count,
		Interval: *interval,
		Topic:    *topic,
	}
	if err := Run(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "simulator failed: %v\n", err)
		os.Exit(1)
	}
}
