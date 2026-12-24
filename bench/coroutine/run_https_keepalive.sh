#!/usr/bin/env bash
# HTTPS keep-alive pool benchmark (Nolang): 4 workers x 150 GETs, 5ms latency.
# Generates a throwaway self-signed cert, starts the TLS server, runs 5 rounds.
set -u
cd "$(dirname "$0")/../.." || exit 1
export PATH="/opt/homebrew/opt/llvm/bin:/opt/homebrew/bin:$PATH"
D=bench/coroutine
[ -f "$D/cert.pem" ] || openssl req -x509 -newkey rsa:2048 -keyout "$D/key.pem" \
    -out "$D/cert.pem" -days 1 -nodes -subj "/CN=127.0.0.1" >/dev/null 2>&1
./bin/no build -o "$D/https-keepalive" "$D/https-keepalive.no" >/dev/null || exit 1
python3 "$D/https_server.py" 18914 "$D/cert.pem" "$D/key.pem" >/dev/null 2>&1 &
SRV=$!
sleep 1
for r in 1 2 3 4 5; do
    "$D/https-keepalive"
done
kill $SRV 2>/dev/null
wait $SRV 2>/dev/null
