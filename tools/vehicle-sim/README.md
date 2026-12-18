# vehicle-sim

A fake Tesla for [fleet-telemetry](../..). It connects to a Fleet Telemetry server over
mTLS, streams vehicle records, and prints the ack for each one.

Topics supported: `V` (vehicle data), `alerts` and `errors`.

## Why this exists

Tesla publishes the telemetry protocol, the reference server, and the protobuf
definitions, but nothing that behaves like a car. To test a deployment today you
must register an app, host the server, configure a real vehicle, and wait for it
to report `synced`. Anyone without a car cannot test a config, cannot reproduce a
bug report, and cannot check a change before shipping it.

The server also has no dev or self-signed mode: it derives the client identity
from the issuer CN of the client certificate (`messages/identity.go`,
`knownIssuers`). A local CA therefore has to carry one of those names, which is
why `-gen-certs` creates a CA with CN `TeslaMotors`. Tesla's own integration
tests use the same trick (see `test/integration/config.json`).

## Use

```sh
# 1. build
go build -o /tmp/vehicle-sim ./tools/vehicle-sim

# 2. make a dev CA, a server cert and a vehicle cert (CN is the VIN)
/tmp/vehicle-sim -gen-certs -dir ./dev-certs -vin 5YJ3E1EA7KF000001

# 3. point a fleet-telemetry config at those certs
#    tls.ca_file      = ./dev-certs/ca.pem
#    tls.server_cert  = ./dev-certs/server.pem
#    tls.server_key   = ./dev-certs/server-key.pem
#    records          = {"V": ["logger"]}

# 4. run the server, then
/tmp/vehicle-sim -dir ./dev-certs -host 127.0.0.1 -port 4443 \
  -vin 5YJ3E1EA7KF000001 -count 5 -interval 1s
```

Expected simulator output:

```
connected to wss://127.0.0.1:4443/ as vin=5YJ3E1EA7KF000001
sent record 1, ack=1/V
sent record 2, ack=2/V
```

Expected server output, per record:

```
msg=record_payload data="map[BatteryLevel:map[doubleValue:78.5] ... VehicleSpeed:map[doubleValue:41] ... Vin:5YJ3E1EA7KF000001]"
msg=message_respond response_type=ack txid=1 record_type=V
```

`./e2e.sh` does all of the above against a freshly built server binary and fails
loudly if no ack comes back. `go test ./tools/vehicle-sim/` runs without a server:
it decodes each payload with the server's own `telemetry.NewRecord`, so a payload
that the server could not read fails the test.

## What it does not do

- No `connectivity` records: the server generates those itself on socket connect
  and disconnect, a vehicle never sends them.
- It does not implement reliable-ack waits or rate-limit backoff; it sends at the
  interval you give it.
- The record contents are plausible but synthetic (speed, odometer, SOC, gear, one
  alert, one error).

## Not affiliated

This is an independent developer tool. It is not written, endorsed or supported
by Tesla, and the dev certificates it generates are for local testing only.
