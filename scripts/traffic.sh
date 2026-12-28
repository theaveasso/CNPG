#!/bin/sh
# Steady traffic through the gateway until Ctrl+C, so Jaeger and the dashboard have something
# to show: Alice checks her balance, and sends Bob a cent every few seconds. After ten, the
# risk rules refuse more for a while: start transfer with TRANSFER_RISK_MAX_COUNT=1000 to avoid it.
set -eu
api=${API:-http://localhost:8080}
run=$(date +%s)

field() { sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p"; }

sign_in() {
    user="{\"email\":\"$1-$run@example.com\",\"password\":\"a load test password\"}"
    curl -sf "$api/v1/auth/register" -d "$user" >/dev/null
    curl -sf "$api/v1/auth/login" -d "$user" | field access_token
}

open_wallet() {
    curl -sf "$api/v1/wallets" -H "Authorization: Bearer $1" -d '{"currency":"USD"}' | field id
}

alice=$(sign_in alice)
bob=$(sign_in bob)
from=$(open_wallet "$alice")
to=$(open_wallet "$bob")
curl -sf -o /dev/null "$api/v1/wallets/$from/deposits" -H "Authorization: Bearer $alice" \
    -H "Idempotency-Key: deposit" -d '{"amount":10000,"currency":"USD"}'

echo "sending traffic until Ctrl+C"
n=0
while true; do
    if [ $((n % 8)) -eq 0 ]; then
        curl -s -o /dev/null "$api/v1/transfers" -H "Authorization: Bearer $alice" -H "Idempotency-Key: transfer-$n" \
            -d "{\"from\":\"$from\",\"to\":\"$to\",\"amount\":1,\"currency\":\"USD\"}"
    else
        curl -s -o /dev/null "$api/v1/wallets/$from/balance" -H "Authorization: Bearer $alice"
    fi
    n=$((n + 1))
    sleep 0.6
done
