#!/bin/bash
# Helpers for calling the MAX v3 REST API with curl and jq.
# Needs bash 4.3+ (namerefs) and GNU date, installed as gdate on macOS.
#
# MAX_API_BASE_URL overrides the API host, the same variable the Go client uses.
# Like there, only the host matters: a path such as /api/v3 is dropped.
base_url=${MAX_API_BASE_URL:-https://max-api.maicoin.com}
base_url=${base_url%%/api/*}
base_url=${base_url%/}

if command -v gdate > /dev/null ; then
    date_cmd=gdate
else
    date_cmd=date
fi

# the server uses seconds
server_ts=$(curl -s "$base_url/api/v3/timestamp" | jq -r '.timestamp')
offset=$(( server_ts - $(date "+%s") ))

function nonce()
{
    echo $(( $($date_cmd "+%s%N") / 1000000 + offset * 1000 ))
}

# to_json prints the given "key value" arguments as a JSON object of strings.
# The nonce is the only number.
function to_json()
{
    jq -c -n '$ARGS.positional as $a
        | reduce range(0; $a | length; 2) as $i ({}; . + { ($a[$i]): $a[$i + 1] })
        | .nonce |= tonumber' --args -- "$@"
}

function hmac_sha256()
{
    local value=$1
    local key=$2
    echo -n "$value" | openssl dgst -sha256 -hmac "$key" | sed -e 's/^.* //'
}

# send_auth_request sends a signed request. The signed payload has the nonce,
# the path and the parameters. The parameters themselves are sent in the query
# string for GET, and in the JSON body otherwise.
function send_auth_request()
{
    local req_method=$1
    local req_path=$2
    local -n req_params=$3

    local fields=(nonce "$(nonce)")
    local k
    for k in "${!req_params[@]}"
    do
        fields+=("$k" "${req_params[$k]}")
    done

    local encoded_payload
    encoded_payload=$(to_json "${fields[@]}" path "$req_path" | tr -d '\n' | base64 | tr -d '\n')

    local payload_sig
    payload_sig=$(hmac_sha256 "$encoded_payload" "$MAX_API_SECRET")

    local data_args=()
    if [[ $req_method == "GET" ]] ; then
        data_args+=(-G)
        local i
        for (( i = 0; i < ${#fields[@]}; i += 2 ))
        do
            data_args+=(--data-urlencode "${fields[i]}=${fields[i + 1]}")
        done
    else
        data_args+=(--data "$(to_json "${fields[@]}")")
    fi

    curl -s -X "$req_method" -H "Content-Type: application/json" \
        -H "Accept: application/json" \
        -H "X-MAX-ACCESSKEY: $MAX_API_KEY" \
        -H "X-MAX-PAYLOAD: $encoded_payload" \
        -H "X-MAX-SIGNATURE: $payload_sig" \
        "${data_args[@]}" \
        "${base_url}${req_path}" | jq
}

# accounts prints the balances of the spot wallet
function accounts()
{
    declare -A params=()
    send_auth_request "GET" "/api/v3/wallet/spot/accounts" params
}

function depth()
{
    local market=$1
    curl -s -G --data-urlencode "market=$market" "$base_url/api/v3/depth" | jq
}

function submitOrder()
{
    send_auth_request "POST" "/api/v3/wallet/spot/order" "$1"
}

function cancelOrder()
{
    declare -A params=()
    params[id]=$1
    send_auth_request "DELETE" "/api/v3/order" params
}

function openOrders()
{
    send_auth_request "GET" "/api/v3/wallet/spot/orders/open" "$1"
}

function myOrder()
{
    send_auth_request "GET" "/api/v3/order" "$1"
}

function myTrades()
{
    send_auth_request "GET" "/api/v3/wallet/spot/trades" "$1"
}

function rewards()
{
    send_auth_request "GET" "/api/v3/rewards" "$1"
}

function deposits()
{
    send_auth_request "GET" "/api/v3/deposits" "$1"
}

function withdrawals()
{
    send_auth_request "GET" "/api/v3/withdrawals" "$1"
}


# accounts | jq '.[] | select(.currency == "usdt")'

# declare -A order_params=()
# order_params[market]="ethusdt"
# order_params[side]="buy"
# order_params[volume]="0.05"
# # order_params[price]="585"
# order_params[ord_type]="market"
# submitOrder order_params

# declare -A my_trades_params=()
# my_trades_params[market]="ethusdt"
# myTrades my_trades_params

# declare -A open_orders_params=()
# open_orders_params[market]="ethusdt"
# openOrders open_orders_params
