package core

import "github.com/prometheus/client_golang/prometheus"

var (
	metricsExecutionFeedTrades = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "bbgo_execution_feed_trades_total",
			Help: "trades emitted by the execution feed, by where they were received from; source=rest counts the trades the stream missed",
		},
		[]string{"session", "exchange", "source"},
	)

	metricsExecutionFeedTradeFeeUpdates = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "bbgo_execution_feed_trade_fee_updates_total",
			Help: "trades whose fee settled after they were emitted",
		},
		[]string{"session", "exchange"},
	)

	metricsExecutionFeedOrderUpdates = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "bbgo_execution_feed_order_updates_total",
			Help: "order updates emitted by the execution feed, by where they were received from; source=reconcile counts the updates the stream missed",
		},
		[]string{"session", "exchange", "source"},
	)

	metricsExecutionFeedQueryErrors = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "bbgo_execution_feed_query_errors_total",
			Help: "failed REST queries of the execution feed",
		},
		[]string{"session", "exchange"},
	)

	metricsExecutionFeedPersistRecords = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "bbgo_execution_feed_persist_records_total",
			Help: "records the execution feed handed to the database writer, by kind (trade, order) and result (written, dropped, failed)",
		},
		[]string{"session", "exchange", "kind", "result"},
	)

	metricsExecutionFeedPersistQueue = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "bbgo_execution_feed_persist_queue_depth",
			Help: "records waiting for the database writer",
		},
		[]string{"session", "exchange"},
	)

	metricsExecutionFeedPersistBatchSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "bbgo_execution_feed_persist_batch_seconds",
			Help:    "time to write one batch to the database",
			Buckets: prometheus.ExponentialBuckets(0.005, 2, 12),
		},
		[]string{"session", "exchange"},
	)

	metricsExecutionFeedPersistLag = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "bbgo_execution_feed_persist_lag_seconds",
			Help: "how long the oldest record of the last batch waited before it was written",
		},
		[]string{"session", "exchange"},
	)

	metricsExecutionFeedBackfilled = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "bbgo_execution_feed_backfilled_total",
			Help: "records missing from the database that the startup backfill wrote, by kind (trade, order)",
		},
		[]string{"session", "exchange", "kind"},
	)
)

func init() {
	prometheus.MustRegister(
		metricsExecutionFeedTrades,
		metricsExecutionFeedTradeFeeUpdates,
		metricsExecutionFeedOrderUpdates,
		metricsExecutionFeedQueryErrors,
		metricsExecutionFeedPersistRecords,
		metricsExecutionFeedPersistQueue,
		metricsExecutionFeedPersistBatchSeconds,
		metricsExecutionFeedPersistLag,
		metricsExecutionFeedBackfilled,
	)
}
