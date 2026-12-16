# Fubon sidecar

The Fubon exchange adapter (`pkg/exchange/fubon`) cannot talk to the broker directly: the broker
publishes futures SDKs for Python, C# and Node.js only, and no wire protocol. This sidecar is a
small local process that wraps the Python SDK and serves the adapter over gRPC. The protocol is
[`../fubonpb/fubon.proto`](../fubonpb/fubon.proto).

It is read-only for now:

| RPC | What it does |
| --- | --- |
| `Status` | Reports the futures account the sidecar is logged in to, and the sidecar and SDK versions. |
| `GetMarketDataToken` | Returns the token the market data HTTP API expects in the `X-SDK-TOKEN` header. The token is cached; `refresh` asks the SDK for a new one. |

Market data itself is plain HTTP and is queried by the adapter, not through the sidecar.

## Security

- The sidecar listens on a unix socket with mode `0600` and opens no TCP port. Whoever can open
  the socket can use the logged-in session. The sidecar refuses to start unless the socket's
  directory is owned by you with mode `0700`, or if a process is already serving on that path or
  this cannot be ruled out (another sidecar is detected by the lock it holds on `<socket>.lock`
  while it runs). Keep that directory under directories only you or root can write to.
- Credentials are read from the sidecar's environment only. They are never sent to bbgo.
- The SDK writes a `log/` directory into the working directory. The sidecar runs with umask `077`
  so only you can read it, and it is git-ignored; treat it as sensitive. A `log/` directory that
  already exists keeps its permissions, so close it yourself if something else created it.

## Setup

Python 3 and an account with the broker's trading API enabled are required. Tested with
`fubon-neo` 2.5.0 and `grpcio` 1.86.1 on macOS. Linux should work the same; Windows is not
supported (unix sockets and file locks).

```sh
cd pkg/exchange/fubon/sidecar
python3 -m venv .venv && . .venv/bin/activate
pip install -r requirements.txt
# install the broker SDK (fubon-neo) as the broker's documentation describes; it is not on this list
python -m grpc_tools.protoc -I../fubonpb --python_out=. --grpc_python_out=. ../fubonpb/fubon.proto
```

The last command generates `fubon_pb2.py` and `fubon_pb2_grpc.py`. They are not committed; run it
again whenever `fubon.proto` changes.

## Run

| Variable | Meaning |
| --- | --- |
| `FUBON_ID` | Login id |
| `FUBON_PASSWORD` | Login password |
| `FUBON_CERT_PATH` | Path of the certificate file (`.pfx`) |
| `FUBON_CERT_PASSWORD` | Certificate password |
| `FUBON_SIDECAR_SOCKET` | Path of the unix socket to listen on. Keep it short: socket paths are limited to about 100 bytes. |
| `FUBON_ACCOUNT` | Optional. The futures account to use when the login has more than one. |
| `FUBON_URL` | Optional. Only for the broker's test environment. |

```sh
python server.py
```

The sidecar logs in, then prints `fubon sidecar <version> serving on <socket>`. It exits with a
message if the login fails or the futures account is ambiguous. Run one sidecar per account, each
on its own socket path.
Stop it with `SIGTERM` or Ctrl-C.

## Test

The tests use a fake SDK and need neither an account nor the network:

```sh
pip install pytest
python -m pytest
```

They are not part of the repository's CI.

## Known limits

- The session is established once at start. If the broker drops it, `GetMarketDataToken` with
  `refresh` fails with `UNAVAILABLE`; restart the sidecar.
- The token does not expose its expiry, so the adapter has to refresh on rejection (HTTP 401).
- Only one token exchange runs at a time; a request that arrives during one fails with
  `UNAVAILABLE` at once instead of waiting, so the caller has to retry.
- While the SDK exchanges a token it blocks the whole sidecar process, so no request is answered,
  `Status` included. That normally takes a fraction of a second. If the broker connection stalls, it
  lasts until the SDK gives up, about 60 seconds with `fubon-neo` 2.5.0, and `SIGTERM` takes effect
  only after that. Set a deadline on every call. The refresh then fails with `UNAVAILABLE`; the
  cached token and `Status` are served again, but the session is gone, so restart the sidecar.
