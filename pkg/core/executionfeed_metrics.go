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
)

func init() {
	prometheus.MustRegister(
		metricsExecutionFeedTrades,
		metricsExecutionFeedTradeFeeUpdates,
		metricsExecutionFeedOrderUpdates,
		metricsExecutionFeedQueryErrors,
	)
}
