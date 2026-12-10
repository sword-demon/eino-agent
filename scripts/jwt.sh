#!/usr/bin/env bash
# Mint an HS256 JWT for local testing and e2e.
#
#   AUTH_JWT_SECRET=<32+ bytes> ./scripts/jwt.sh <sub> [ttl-seconds]
#
# The token is printed to stdout; the secret is never printed or stored.
set -euo pipefail

sub=${1:?usage: jwt.sh <sub> [ttl-seconds]}
ttl=${2:-3600}
: "${AUTH_JWT_SECRET:?AUTH_JWT_SECRET is required}"

AUTH_JWT_SECRET=$AUTH_JWT_SECRET SUB=$sub TTL=$ttl python3 -I - <<'PY'
import base64, hashlib, hmac, json, os, time


def encode(raw):
    return base64.urlsafe_b64encode(raw).rstrip(b"=").decode()


header = encode(json.dumps({"alg": "HS256", "typ": "JWT"}, separators=(",", ":")).encode())
now = int(time.time())
payload = encode(json.dumps(
    {"sub": os.environ["SUB"], "iat": now, "exp": now + int(os.environ["TTL"])},
    separators=(",", ":"),
).encode())
signing = f"{header}.{payload}".encode()
signature = encode(hmac.new(os.environ["AUTH_JWT_SECRET"].encode(), signing, hashlib.sha256).digest())
print(f"{header}.{payload}.{signature}")
PY
