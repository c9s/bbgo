# GRPC server

## Integrating GRPC services

### Install Evans

```shell
brew tap ktr0731/evans
brew install evans
```

Start your bbgo with gRPC server option:

```shell
go run ./cmd/bbgo run --config grid_kucoin.yaml  --debug --enable-grpc
```

The gRPC server port is located at 50051 (default port), you can use evans to connect to the gRPC server:

```shell
evans --host localhost --port 50051 -r repl
```

```shell
bbgo@localhost:6688> package bbgo
bbgo@localhost:6688> show service
bbgo@localhost:6688> show message
```

You can use evans to get the description of a message:

```shell
bbgo@localhost:6688> desc QueryKLinesRequest
+-----------+-------------+----------+
|   FIELD   |    TYPE     | REPEATED |
+-----------+-------------+----------+
| exchange  | TYPE_STRING | false    |
| interval  | TYPE_STRING | false    |
| limit     | TYPE_INT64  | false    |
| symbol    | TYPE_STRING | false    |
| timestamp | TYPE_INT64  | false    |
+-----------+-------------+----------+
```


You can send the request via evans:

```shell
evans --port 50051 -r cli call --file evans/userDataService/subscribe_kucoin.json  bbgo.UserDataService.Subscribe
evans --port 50051 -r cli call --file evans/marketDataService/subscribe_kline_kucoin.json  bbgo.MarketDataService.Subscribe
```

## Subscribing to market data

`MarketDataService.Subscribe` streams the `BOOK`, `TRADE` and `KLINE` channels (closed klines only).

- `exchange` is the session name in your `bbgo.yaml`, not the exchange name.
- Every call opens its own connection to the exchange. To change the subscriptions, call it again.
- Replace the local order book on every `SNAPSHOT` event and apply the `UPDATE` events to it. A new
  snapshot can arrive at any time, e.g. after bbgo reconnected to the exchange.
- The call ends with `UNAVAILABLE` if bbgo can not connect to the exchange, and with
  `RESOURCE_EXHAUSTED` if the client reads too slowly. Events are never skipped, so subscribe again
  and start from the new snapshot.



