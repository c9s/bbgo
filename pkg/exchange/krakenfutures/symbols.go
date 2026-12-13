package krakenfutures

import (
	"fmt"
	"strings"
	"sync"

	"github.com/c9s/bbgo/pkg/exchange/krakenfutures/krakenfuturesapi"
)

// perpetualPrefix is the symbol prefix of the multi-collateral perpetuals, PF_XBTUSD. The fixed
// maturity contracts (FF_XBTUSD_261225) are not listed as markets: they expire, and a bbgo
// symbol cannot tell two maturities of one pair apart.
const perpetualPrefix = "PF_"

// symbolRegistry maps the bbgo symbols (BTCUSD) to the Kraken Futures contract symbols
// (PF_XBTUSD) and back. The bbgo symbol is the instrument's base and quote, which Kraken
// already reports normalized (BTC, not XBT).
type symbolRegistry struct {
	mu sync.RWMutex

	bySymbol map[string]krakenfuturesapi.Instrument
	byLocal  map[string]string
}

func newSymbolRegistry() *symbolRegistry {
	return &symbolRegistry{
		bySymbol: map[string]krakenfuturesapi.Instrument{},
		byLocal:  map[string]string{},
	}
}

// isPerpetual reports whether the instrument is a listed perpetual.
func isPerpetual(i krakenfuturesapi.Instrument) bool {
	return strings.HasPrefix(strings.ToUpper(i.Symbol), perpetualPrefix) && i.Base != "" && i.Quote != ""
}

func toGlobalSymbolOf(i krakenfuturesapi.Instrument) string {
	return toGlobalCurrency(i.Base) + toGlobalCurrency(i.Quote)
}

// update replaces the registry with the perpetuals among the instruments.
func (r *symbolRegistry) update(instruments []krakenfuturesapi.Instrument) {
	bySymbol := map[string]krakenfuturesapi.Instrument{}
	byLocal := map[string]string{}

	for _, i := range instruments {
		if !isPerpetual(i) {
			continue
		}

		symbol := toGlobalSymbolOf(i)
		bySymbol[symbol] = i
		byLocal[strings.ToUpper(i.Symbol)] = symbol
	}

	r.mu.Lock()
	r.bySymbol = bySymbol
	r.byLocal = byLocal
	r.mu.Unlock()
}

func (r *symbolRegistry) loaded() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.bySymbol) > 0
}

// lookup returns the instrument of a bbgo symbol.
func (r *symbolRegistry) lookup(symbol string) (krakenfuturesapi.Instrument, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	i, ok := r.bySymbol[symbol]
	if !ok {
		return krakenfuturesapi.Instrument{}, fmt.Errorf("krakenfutures: unknown symbol %s", symbol)
	}

	return i, nil
}

// toLocalSymbol returns the contract symbol of a bbgo symbol, BTCUSD -> PF_XBTUSD.
func (r *symbolRegistry) toLocalSymbol(symbol string) (string, error) {
	i, err := r.lookup(symbol)
	if err != nil {
		return "", err
	}

	return i.Symbol, nil
}

// toGlobalSymbol returns the bbgo symbol of a contract symbol, in any case: the history api
// and the Unified WebSocket do not always use the same case as /instruments.
func (r *symbolRegistry) toGlobalSymbol(local string) (string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	symbol, ok := r.byLocal[strings.ToUpper(local)]
	if !ok {
		return "", fmt.Errorf("krakenfutures: unknown contract %s", local)
	}

	return symbol, nil
}

// toGlobalCurrency normalizes a currency code: upper case, and XBT is BTC.
func toGlobalCurrency(c string) string {
	c = strings.ToUpper(c)
	if c == "XBT" {
		return "BTC"
	}

	return c
}
