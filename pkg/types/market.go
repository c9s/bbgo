package types

import (
	"fmt"
	"math"
	"strconv"

	"github.com/leekchan/accounting"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types/currency"
)

type Market struct {
	Exchange ExchangeName `json:"exchange,omitempty"`

	Symbol string `json:"symbol"`

	// LocalSymbol is used for exchange's API (exchange package internal)
	LocalSymbol string `json:"localSymbol,omitempty"`

	// PricePrecision is the precision used for formatting price, 8 = 8 decimals
	// can be converted from price tick step size, e.g.
	//    int(math.Log10(price step size))
	PricePrecision int `json:"pricePrecision"`

	// VolumePrecision is the precision used for formatting quantity and volume, 8 = 8 decimals
	// can be converted from step size, e.g.
	//    int(math.Log10(quantity step size))
	VolumePrecision int `json:"volumePrecision"`

	// QuotePrecision is the precision used for formatting quote quantity
	// e.g. in BTC/USDT market, if you want to format the USDT amount with 2 decimals, then QuotePrecision = 2
	QuotePrecision int `json:"quotePrecision"`

	// QuoteCurrency is the currency name for quote, e.g. USDT in BTC/USDT, USDC in BTC/USDC
	QuoteCurrency string `json:"quoteCurrency"`

	// BaseCurrency is the current name for base, e.g. BTC in BTC/USDT, ETH in ETH/USDC
	BaseCurrency string `json:"baseCurrency"`

	// The MIN_NOTIONAL filter defines the minimum notional value allowed for an order on a symbol.
	// An order's notional value is the price * quantity
	MinNotional fixedpoint.Value `json:"minNotional,omitempty"`
	MinAmount   fixedpoint.Value `json:"minAmount,omitempty"`

	// The LOT_SIZE filter defines the quantity
	MinQuantity fixedpoint.Value `json:"minQuantity,omitempty"`

	// MaxQuantity is currently not used in the code
	MaxQuantity fixedpoint.Value `json:"maxQuantity,omitempty"`

	// StepSize is the step size of quantity
	// can be converted from precision, e.g.
	//    1.0 / math.Pow10(m.BaseUnitPrecision)
	StepSize fixedpoint.Value `json:"stepSize,omitempty"`

	// TickSize is the step size of price
	TickSize fixedpoint.Value `json:"tickSize,omitempty"`

	MinPrice fixedpoint.Value `json:"minPrice,omitempty"`
	MaxPrice fixedpoint.Value `json:"maxPrice,omitempty"`

	ContractValue fixedpoint.Value `json:"contractValue,omitempty"`
}

// IsDustQuantity reports whether the quantity is too small to be ordered. The minimum quantity itself
// can be ordered, so it is not dust.
func (m Market) IsDustQuantity(quantity, price fixedpoint.Value) bool {
	if quantity.Sign() < 0 {
		quantity = quantity.Abs()
	}

	return quantity.IsZero() || quantity.Compare(m.MinQuantity) < 0 || quantity.Mul(price).Compare(m.MinNotional) <= 0
}

// TruncateQuantity uses the step size to truncate floating number, in order to avoid the rounding issue
func (m Market) TruncateQuantity(quantity fixedpoint.Value) fixedpoint.Value {
	if m.StepSize.IsZero() {
		return quantity
	}

	var ts = m.StepSize.Float64()
	var prec = int(math.Round(math.Log10(ts) * -1.0))
	var pow10 = math.Pow10(prec)

	qf := math.Trunc(quantity.Float64() * pow10)
	qf = qf / pow10

	qs := strconv.FormatFloat(qf, 'f', prec, 64)
	return fixedpoint.MustNewFromString(qs)
}

// TruncateQuoteQuantity uses the tick size to truncate floating number, in order to avoid the rounding issue
// this is usually used for calculating the order size from the quote quantity.
func (m Market) TruncateQuoteQuantity(quantity fixedpoint.Value) fixedpoint.Value {
	if m.TickSize.IsZero() {
		return quantity
	}

	ts := m.TickSize.Float64()
	prec := int(math.Round(math.Log10(ts) * -1.0))
	pow10 := math.Pow10(prec)

	qf := math.Trunc(quantity.Float64() * pow10)
	qf = qf / pow10

	qs := strconv.FormatFloat(qf, 'f', prec, 64)
	return fixedpoint.MustNewFromString(qs)
}

// GreaterThanMinimalOrderQuantity ensures that your given balance could fit the minimal order quantity
// when side = sell, then available = base balance
// when side = buy, then available = quote balance
// The balance will be truncated first in order to calculate the minimal notional and minimal quantity
// The adjusted (truncated) order quantity will be returned
func (m Market) GreaterThanMinimalOrderQuantity(
	side SideType, price, available fixedpoint.Value,
) (fixedpoint.Value, bool) {
	switch side {
	case SideTypeSell:
		available = m.TruncateQuantity(available)

		if available.Compare(m.MinQuantity) < 0 {
			return fixedpoint.Zero, false
		}

		quoteAmount := price.Mul(available)
		if quoteAmount.Compare(m.MinNotional) < 0 {
			return fixedpoint.Zero, false
		}

		return available, true

	case SideTypeBuy:
		available = m.TruncateQuoteQuantity(available)

		if available.Compare(m.MinNotional) < 0 {
			return fixedpoint.Zero, false
		}

		quantity := available.Div(price)
		quantity = m.TruncateQuantity(quantity)
		if quantity.Compare(m.MinQuantity) < 0 {
			return fixedpoint.Zero, false
		}

		notional := quantity.Mul(price)
		if notional.Compare(m.MinNotional) < 0 {
			return fixedpoint.Zero, false
		}

		return quantity, true
	}

	return available, true
}

// RoundDownQuantityByPrecision uses the volume precision to round down the quantity
// This is different from the TruncateQuantity, which uses StepSize (it uses fewer fractions to truncate)
func (m Market) RoundDownQuantityByPrecision(quantity fixedpoint.Value) fixedpoint.Value {
	return quantity.Round(m.VolumePrecision, fixedpoint.Down)
}

// RoundUpQuantityByPrecision uses the volume precision to round up the quantity
func (m Market) RoundUpQuantityByPrecision(quantity fixedpoint.Value) fixedpoint.Value {
	return quantity.Round(m.VolumePrecision, fixedpoint.Up)
}

func (m Market) TruncatePrice(price fixedpoint.Value) fixedpoint.Value {
	return fixedpoint.MustNewFromString(m.FormatPrice(price))
}

func (m Market) BaseCurrencyFormatter() *accounting.Accounting {
	a := accounting.DefaultAccounting(m.BaseCurrency, m.VolumePrecision)
	a.Format = "%v %s"
	return a
}

func (m Market) QuoteCurrencyFormatter() *accounting.Accounting {
	var format, symbol string

	switch m.QuoteCurrency {
	case "USDT", "USDC", "USD":
		symbol = "$"
		format = "%s %v"

	default:
		symbol = m.QuoteCurrency
		format = "%v %s"
	}

	a := accounting.DefaultAccounting(symbol, m.PricePrecision)
	a.Format = format
	return a
}

func (m Market) FormatPriceCurrency(val fixedpoint.Value) string {
	switch m.QuoteCurrency {

	case "USD", "USDT":
		return currency.USD.FormatMoney(val)

	case "BTC":
		return currency.BTC.FormatMoney(val)

	case "BNB":
		return currency.BNB.FormatMoney(val)

	}

	return m.FormatPrice(val)
}

func (m Market) FormatPrice(val fixedpoint.Value) string {
	// p := math.Pow10(m.PricePrecision)
	if m.TickSize.IsZero() {
		return val.String()
	}

	return FormatPrice(val, m.TickSize)
}

func FormatPrice(price fixedpoint.Value, tickSize fixedpoint.Value) string {
	prec := int(math.Round(math.Log10(tickSize.Float64()) * -1.0))
	return price.FormatString(prec)
}

func (m Market) FormatQuantity(val fixedpoint.Value) string {
	return formatQuantity(val, m.StepSize)
}

func formatQuantity(quantity fixedpoint.Value, lot fixedpoint.Value) string {
	prec := int(math.Round(math.Abs(math.Log10(lot.Float64()))))
	return quantity.FormatString(prec)
}

func (m Market) FormatVolume(val fixedpoint.Value) string {
	return val.FormatString(m.VolumePrecision)
}

func (m Market) CanonicalizeVolume(val fixedpoint.Value) float64 {
	// TODO Round
	p := math.Pow10(m.VolumePrecision)
	return math.Trunc(p*val.Float64()) / p
}

func (m Market) AdjustQuantityByMinQuantity(quantity fixedpoint.Value) fixedpoint.Value {
	return fixedpoint.Max(quantity, m.MinQuantity)
}

func (m Market) RoundUpByStepSize(quantity fixedpoint.Value) fixedpoint.Value {
	return m.RoundByStepSize(quantity, fixedpoint.Up)
}

func (m Market) RoundByStepSize(quantity fixedpoint.Value, mode fixedpoint.RoundingMode) fixedpoint.Value {
	// if m.StepSize is not defined, return the quantity as is
	if m.StepSize.IsZero() {
		return quantity
	}

	ts := m.StepSize.Float64()
	prec := int(math.Round(math.Log10(ts) * -1.0))
	return quantity.Round(prec, mode)
}

// AdjustQuantityByMinNotional adjusts the quantity to make the amount greater than the given minAmount
func (m Market) AdjustQuantityByMinNotional(quantity, currentPrice fixedpoint.Value) fixedpoint.Value {
	// modify quantity for the min amount
	if quantity.IsZero() && m.MinNotional.Sign() > 0 {
		return m.RoundUpByStepSize(m.MinNotional.Div(currentPrice))
	}

	amount := currentPrice.Mul(quantity)
	if amount.Compare(m.MinNotional) < 0 {
		ratio := m.MinNotional.Div(amount)
		quantity = quantity.Mul(ratio)

		return m.RoundUpByStepSize(quantity)
	}

	return quantity
}

// AdjustQuantityByMaxAmount adjusts the quantity to make the amount less than the given maxAmount
func (m Market) AdjustQuantityByMaxAmount(quantity, currentPrice, maxAmount fixedpoint.Value) fixedpoint.Value {
	// modify quantity for the min amount
	amount := currentPrice.Mul(quantity)
	if amount.Compare(maxAmount) < 0 {
		return quantity
	}

	ratio := maxAmount.Div(amount)
	quantity = quantity.Mul(ratio)
	return m.TruncateQuantity(quantity)
}

// AdjustQuantityToContractSize adjusts the quantity to contract size
func (m Market) AdjustQuantityToContractSize(quantity fixedpoint.Value) fixedpoint.Value {
	if m.ContractValue.Sign() <= 0 || m.StepSize.Sign() <= 0 {
		return quantity
	}

	contractQuantity := quantity.Div(m.ContractValue)
	return m.RoundUpByStepSize(contractQuantity)
}

type MarketMap map[string]Market

func (m MarketMap) Add(markets ...Market) {
	for _, market := range markets {
		m[market.Symbol] = market
	}
}

func (m MarketMap) Merge(marketMap MarketMap) MarketMap {
	var result = make(MarketMap, len(m))

	for symbol, market := range m {
		result[symbol] = market
	}

	for symbol, market := range marketMap {
		result[symbol] = market
	}

	return result
}

func (m MarketMap) Has(symbol string) bool {
	_, ok := m[symbol]
	return ok
}

func (m MarketMap) FindPair(asset, quote string) (Market, bool) {
	symbol := asset + quote
	if market, ok := m[symbol]; ok {
		return market, true
	}

	reversedSymbol := quote + asset
	if market, ok := m[reversedSymbol]; ok {
		return market, true
	}

	return Market{}, false
}

// FindAssetMarkets returns the markets that contains the given asset
func (m MarketMap) FindAssetMarkets(assets ...string) MarketMap {
	var markets = make(MarketMap)
	for symbol, market := range m {
		for _, asset := range assets {
			if market.BaseCurrency == asset {
				markets[symbol] = market
			}
		}
	}

	return markets
}

// Validate checks if the Market fields are valid.
func (m *Market) Validate() error {
	if m.Symbol == "" {
		return fmt.Errorf("symbol is empty")
	}
	if m.BaseCurrency == "" {
		return fmt.Errorf("baseCurrency is empty")
	}
	if m.QuoteCurrency == "" {
		return fmt.Errorf("quoteCurrency is empty")
	}
	if m.PricePrecision < 0 {
		return fmt.Errorf("pricePrecision is negative")
	}
	if m.VolumePrecision < 0 {
		return fmt.Errorf("volumePrecision is negative")
	}

	if !m.TickSize.IsZero() && m.TickSize.Sign() <= 0 {
		return fmt.Errorf("tickSize must be positive")
	}

	if !m.StepSize.IsZero() && m.StepSize.Sign() <= 0 {
		return fmt.Errorf("stepSize must be positive")
	}

	if !m.MinQuantity.IsZero() && m.MinQuantity.Sign() <= 0 {
		return fmt.Errorf("minQuantity must be positive")
	}
	if !m.MinNotional.IsZero() && m.MinNotional.Sign() <= 0 {
		return fmt.Errorf("minNotional must be positive")
	}

	return nil
}
