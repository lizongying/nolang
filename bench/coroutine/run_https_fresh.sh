#!/usr/bin/env bash
# HTTPS fresh-connection benchmark (Nolang).
#
# Two measurements against a server that closes every connection:
#   1. 4 workers x 150 GETs, 5ms per request  -> wall time
#   2. 4 workers x 5 GETs, 200ms handshake delay -> overlap factor
# (2) makes the handshake latency dominate, which is what proves the
# M3 non-blocking handshake actually suspends instead of blocking the loop.
set -u
cd "$(dirname "$0")/../.." || exit 1
export PATH="/opt/homebrew/opt/llvm/bin:/opt/homebrew/bin:$PATH"
D=bench/coroutine
PORT=18915
[ -f "$D/cert.pem" ] || openssl req -x509 -newkey rsa:2048 -keyout "$D/key.pem" \
    -out "$D/cert.pem" -days 1 -nodes -subj "/CN=127.0.0.1" >/dev/null 2>&1

sed "s/18914/$PORT/" "$D/https-keepalive.no" > /tmp/https-fresh.no
./bin/no build -o /tmp/https-fresh /tmp/https-fresh.no >/dev/null || exit 1
sed "s/18914/$PORT/" "$D/https-keepalive.no" | sed 's/w-into(ch, 150)/w-into(ch, 5)/' \
    > /tmp/https-hsdelay.no
./bin/no build -o /tmp/https-hsdelay /tmp/https-hsdelay.no >/dev/null || exit 1

echo "== fresh 4x150 @5ms (server closes each connection)"
CLOSE=1 python3 "$D/https_server.py" "$PORT" "$D/cert.pem" "$D/key.pem" >/dev/null 2>&1 &
SRV=$!
sleep 1
for r in 1 2 3; do /tmp/https-fresh; done
kill $SRV 2>/dev/null; wait $SRV 2>/dev/null

echo "== fresh 4x5 @200ms handshake delay (overlap check)"
CLOSE=1 HS_DELAY=0.2 python3 "$D/https_server.py" "$PORT" "$D/cert.pem" "$D/key.pem" >/dev/null 2>&1 &
SRV=$!
sleep 1
for r in 1 2 3; do /tmp/https-hsdelay; done
kill $SRV 2>/dev/null; wait $SRV 2>/dev/null
