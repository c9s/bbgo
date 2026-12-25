package backtest

import (
	"fmt"
	"sort"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/types"
)

func CollectSubscriptionIntervals(environ *bbgo.Environment) (allKLineIntervals map[types.Interval]struct{}, requiredInterval types.Interval, backTestIntervals []types.Interval) {
	// default extra back-test intervals
	backTestIntervals = []types.Interval{types.Interval1h, types.Interval1d}
	// all subscribed intervals
	allKLineIntervals = make(map[types.Interval]struct{})

	for _, interval := range backTestIntervals {
		allKLineIntervals[interval] = struct{}{}
	}
	// default interval is 1m for all exchanges
	requiredInterval = types.Interval1m
	for _, session := range environ.Sessions() {
		for _, sub := range session.Subscriptions {
			if sub.Channel == types.KLineChannel {
				if sub.Options.Interval.Seconds()%60 > 0 {
					// if any subscription interval is less than 60s, then we will use 1s for back-testing
					requiredInterval = types.Interval1s
					logrus.Warnf("found kline subscription interval less than 60s, modify default backtest interval to 1s")
				}
				allKLineIntervals[sub.Options.Interval] = struct{}{}
			}
		}
	}
	return allKLineIntervals, requiredInterval, backTestIntervals
}

// InitializeExchangeSources prepares one ExchangeDataSource per session, with
// the request for the klines that will feed it; RunExchangeSources replays
// them. The sources are ordered by session name, so a run does not depend on
// map iteration order.
func InitializeExchangeSources(
	sessions map[string]*bbgo.ExchangeSession,
	startTime, endTime time.Time,
	defaultSymbols []string, requiredInterval types.Interval,
	extraIntervals ...types.Interval,
) (exchangeSources []*ExchangeDataSource, err error) {
	names := make([]string, 0, len(sessions))
	for name := range sessions {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		session := sessions[name]
		backtestEx, ok := session.Exchange.(*Exchange)
		if !ok {
			return exchangeSources, fmt.Errorf("backtest: session %s is not a backtest exchange", name)
		}

		req, hasRequest := backtestEx.KLineRequest(startTime, endTime, defaultSymbols, requiredInterval, extraIntervals...)
		src := &ExchangeDataSource{
			Exchange:   backtestEx,
			Session:    session,
			request:    req,
			hasRequest: hasRequest,
		}
		backtestEx.Src = src
		exchangeSources = append(exchangeSources, src)
	}
	return exchangeSources, nil
}
