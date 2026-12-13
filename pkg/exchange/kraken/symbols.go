package kraken

import (
	"fmt"
	"strings"
	"sync"

	"github.com/c9s/bbgo/pkg/exchange/kraken/krakenapi"
)

// pairNames holds every name Kraken uses for one spot pair.
//
// Kraken has no single symbol: the same pair is BTC/USD in the market data endpoints called
// with assetVersion=1 and on WebSocket v2, XBTUSD (the alternate name) in the order objects,
// XXBTZUSD (the internal name) in the trade objects, and XBT/USD on WebSocket v1. None of
// them can be derived from the bbgo symbol (BTCUSD) by string manipulation, because of the
// XBT/BTC rename and the X/Z prefixes that only some assets carry, so they are all read from
// AssetPairs.
type pairNames struct {
	// Symbol is the bbgo symbol, the display base and quote concatenated: BTCUSD.
	Symbol string

	// Display is the display name, BTC/USD. It is the market's LocalSymbol, the pair the
	// market data requests are made with, and the WebSocket v2 symbol.
	Display string

	// AltName is the alternate name, XBTUSD. It is what the order requests are made with:
	// AddOrder documents "pair id or altname".
	AltName string

	// Internal is the internal name, XXBTZUSD.
	Internal string

	// Base and Quote are the display asset names, BTC and USD.
	Base, Quote string
}

// symbolRegistry resolves between the bbgo symbols and the Kraken pair and asset names. It is
// built from the AssetPairs and Assets endpoints, each called with and without
// assetVersion=1; the two namings are joined on the alternate name, which is the same in both.
type symbolRegistry struct {
	mu sync.RWMutex

	bySymbol map[string]pairNames

	// byName maps every pair name (display, alternate, internal, ws v1) to the bbgo symbol.
	byName map[string]string

	// assets maps every asset name (internal, alternate, display) to the display name.
	assets map[string]string
}

func newSymbolRegistry() *symbolRegistry {
	return &symbolRegistry{
		bySymbol: map[string]pairNames{},
		byName:   map[string]string{},
		assets:   map[string]string{},
	}
}

func (r *symbolRegistry) loaded() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.bySymbol) > 0
}

// update replaces the registry content with the given AssetPairs and Assets responses.
//
// displayPairs and displayAssets are the responses with assetVersion=1, internalPairs and
// internalAssets the responses without it. Only the "currency" pairs (crypto and fiat) are
// kept; tokenized assets such as xStocks are skipped.
func (r *symbolRegistry) update(
	displayPairs, internalPairs krakenapi.AssetPairMap,
	displayAssets, internalAssets krakenapi.AssetMap,
) {
	internalByAlt := make(map[string]string, len(internalPairs))
	for internal, p := range internalPairs {
		internalByAlt[p.AltName] = internal
	}

	bySymbol := make(map[string]pairNames, len(displayPairs))
	byName := make(map[string]string, len(displayPairs)*4)
	for display, p := range displayPairs {
		if !isSpotCurrencyPair(p) {
			continue
		}

		names := pairNames{
			Symbol:   p.Base + p.Quote,
			Display:  display,
			AltName:  p.AltName,
			Internal: internalByAlt[p.AltName],
			Base:     p.Base,
			Quote:    p.Quote,
		}

		bySymbol[names.Symbol] = names
		for _, name := range []string{names.Display, names.AltName, names.Internal, p.WSName} {
			if name != "" {
				byName[name] = names.Symbol
			}
		}
	}

	assets := make(map[string]string, len(displayAssets)*3)
	displayByAlt := make(map[string]string, len(displayAssets))
	for display, a := range displayAssets {
		displayByAlt[a.AltName] = display
		assets[display] = display
		assets[a.AltName] = display
	}

	for internal, a := range internalAssets {
		if display, ok := displayByAlt[a.AltName]; ok {
			assets[internal] = display
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.bySymbol = bySymbol
	r.byName = byName
	r.assets = assets
}

func isSpotCurrencyPair(p krakenapi.AssetPair) bool {
	return p.AssetClassBase == "currency" && p.AssetClassQuote == "currency"
}

// lookup returns the names of a bbgo symbol.
func (r *symbolRegistry) lookup(symbol string) (pairNames, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	names, ok := r.bySymbol[symbol]
	if !ok {
		return pairNames{}, fmt.Errorf("kraken: unknown symbol %q", symbol)
	}

	return names, nil
}

// toGlobalSymbol resolves any Kraken pair name to the bbgo symbol.
func (r *symbolRegistry) toGlobalSymbol(name string) (string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	symbol, ok := r.byName[name]
	if !ok {
		return "", fmt.Errorf("kraken: unknown pair %q", name)
	}

	return symbol, nil
}

// toGlobalCurrency resolves any Kraken asset name to the bbgo currency, the display name.
// Unknown assets are returned unchanged.
func (r *symbolRegistry) toGlobalCurrency(asset string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if display, ok := r.assets[asset]; ok {
		return display
	}

	return asset
}

// isSpotBalanceKey reports whether a BalanceEx key is a spot balance. The keys of the other
// wallets carry a suffix: XXBT.F (Kraken Rewards), DOT.S (staked), ETH2.S, USD.HOLD, ...
func isSpotBalanceKey(key string) bool {
	return !strings.Contains(key, ".")
}
