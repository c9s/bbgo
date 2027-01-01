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

### Query orders and trades

`UserDataService` also queries the orders and trades of a session, for example to
catch up after its `Subscribe` stream was disconnected:

| RPC | Returns |
|---|---|
| `QueryOrder` | one order, by `id` or `client_order_id` |
| `QueryOpenOrders` | the open orders of a symbol |
| `QueryClosedOrders` | the closed orders of a symbol in a time range |
| `QueryTrades` | the trades of a symbol, by time range or after `last_trade_id` |

They ask the exchange directly, not the database, and answer `UNIMPLEMENTED` when
the exchange does not support the query. Times are unix times in milliseconds.

One call sends one query and does not page. Exchanges limit the time range and the
number of records differently, and some silently return only a part of a longer
range, so query a long history in ranges shorter than 24 hours and deduplicate the
records.

### Send a request

You can send the request via evans:

```shell
evans -r cli call --file evans/userDataService/subscribe.json  bbgo.UserDataService.Subscribe
evans -r cli call --file evans/marketDataService/subscribe_kline.json  bbgo.MarketDataService.Subscribe
```



