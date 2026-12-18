#!/bin/sh
# End to end check: build the real server, start it with dev certs, connect the
# simulator, and fail if no ack comes back.
#
# Needs libzmq headers (the server links pebbe/zmq4). On Ubuntu without root:
#   apt-get download libzmq3-dev libzmq5 && dpkg-deb -x libzmq3-dev*.deb "$ROOT" \
#     && dpkg-deb -x libzmq5*.deb "$ROOT" && edit "$ROOT"/usr/lib/*/pkgconfig/libzmq.pc
#   export PKG_CONFIG_PATH="$ROOT/usr/lib/x86_64-linux-gnu/pkgconfig"
set -e

REPO=$(cd "$(dirname "$0")/../.." && pwd)
WORK=${WORK:-/tmp/vehicle-sim-e2e}
VIN=${VIN:-5YJ3E1EA7KF000001}
PORT=${PORT:-4443}
BIN="$WORK/fleet-telemetry"
SIM="$WORK/vehicle-sim"
CERTS="$WORK/certs"

rm -rf "$WORK"
mkdir -p "$WORK"

echo "== build server and simulator"
(cd "$REPO" && go build -buildvcs=false -o "$BIN" ./cmd)
(cd "$REPO" && go build -buildvcs=false -o "$SIM" ./tools/vehicle-sim)

echo "== generate dev certs"
"$SIM" -gen-certs -dir "$CERTS" -vin "$VIN"

cat > "$WORK/config.json" <<JSON
{
  "host": "127.0.0.1",
  "port": $PORT,
  "log_level": "debug",
  "tls": {
    "server_cert": "$CERTS/server.pem",
    "server_key": "$CERTS/server-key.pem",
    "ca_file": "$CERTS/ca.pem"
  },
  "records": { "V": ["logger"], "alerts": ["logger"], "errors": ["logger"] },
  "logger": { "verbose": true }
}
JSON

echo "== start server"
"$BIN" -config "$WORK/config.json" > "$WORK/server.log" 2>&1 &
SRV=$!
trap 'kill $SRV 2>/dev/null || true' EXIT
sleep 2
if ! kill -0 $SRV 2>/dev/null; then
  echo "FAIL: server exited"; cat "$WORK/server.log"; exit 1
fi

echo "== run simulator (vehicle data)"
"$SIM" -dir "$CERTS" -host 127.0.0.1 -port "$PORT" -vin "$VIN" -count 3 -interval 200ms -topic V | tee "$WORK/sim.log"

echo "== run simulator (alerts)"
"$SIM" -dir "$CERTS" -host 127.0.0.1 -port "$PORT" -vin "$VIN" -count 1 -topic alerts | tee -a "$WORK/sim.log"

echo "== run simulator (errors)"
"$SIM" -dir "$CERTS" -host 127.0.0.1 -port "$PORT" -vin "$VIN" -count 1 -topic errors | tee -a "$WORK/sim.log"

sleep 1
kill $SRV 2>/dev/null || true
sleep 1
trap - EXIT

echo "== checks"
grep -q "sent record 3, ack=3/V" "$WORK/sim.log" || { echo "FAIL: no ack for record 3"; exit 1; }
grep -q "record_payload" "$WORK/server.log" || { echo "FAIL: server never dispatched a record"; exit 1; }
grep -q "vin=$VIN" "$WORK/server.log" || { echo "FAIL: server did not see the VIN"; exit 1; }
grep -q "response_type=ack" "$WORK/server.log" || { echo "FAIL: server never acked"; exit 1; }
grep -q "ack=1/alerts" "$WORK/sim.log" || { echo "FAIL: no ack for alerts"; exit 1; }
grep -q "ack=1/errors" "$WORK/sim.log" || { echo "FAIL: no ack for errors"; exit 1; }

echo "PASS: V, alerts and errors records dispatched and acked for vin=$VIN"
echo "logs: $WORK/server.log $WORK/sim.log"
