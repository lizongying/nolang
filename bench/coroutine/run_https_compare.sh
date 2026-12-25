#!/usr/bin/env bash
# HTTPS fresh-connection benchmark across Nolang / Go / Rust(tokio).
#
# Server: https_server.py with CLOSE=1 (every response closes the connection),
# so each request pays a full TCP + TLS handshake. 4 workers x 150 requests,
# 5ms server delay, 5 rounds each (median reported by the caller).
set -u
cd "$(dirname "$0")/../.." || exit 1
export PATH="/opt/homebrew/opt/llvm/bin:/opt/homebrew/bin:$PATH"
export SDKROOT="$(xcrun --show-sdk-path)"
D=bench/coroutine
PORT=18915
[ -f "$D/cert.pem" ] || openssl req -x509 -newkey rsa:2048 -keyout "$D/key.pem" \
    -out "$D/cert.pem" -days 1 -nodes -subj "/CN=127.0.0.1" >/dev/null 2>&1

sed "s/18914/$PORT/" "$D/https-keepalive.no" > /tmp/https-fresh.no
./bin/no build -o /tmp/https-fresh-no /tmp/https-fresh.no >/dev/null || exit 1
go build -o /tmp/https-fresh-go "$D/https_conc.go" || exit 1
( cd "$D/rust" && cargo build --release --quiet ) || exit 1

CLOSE=1 python3 "$D/https_server.py" "$PORT" "$D/cert.pem" "$D/key.pem" >/dev/null 2>&1 &
SRV=$!
sleep 1
for r in 1 2 3 4 5; do
    /tmp/https-fresh-no
    /tmp/https-fresh-go -url "https://127.0.0.1:$PORT/"
    "$D/rust/target/release/https_conc"
done
kill $SRV 2>/dev/null
wait $SRV 2>/dev/null
