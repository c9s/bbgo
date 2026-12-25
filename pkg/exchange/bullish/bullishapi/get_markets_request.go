package bullishapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types/strint"
)

// Market is a market of any type. Only the fields an adapter needs are modelled.
//
// The precisions are integers in the spec but strings on the wire, which fixedpoint.Value
// decodes either way.
type Market struct {
	MarketID   string     `json:"marketId"`
	Symbol     string     `json:"symbol"`
	MarketType MarketType `json:"marketType"`

	BaseSymbol   string `json:"baseSymbol"`
	QuoteSymbol  string `json:"quoteSymbol"`
	BaseAssetID  string `json:"baseAssetId"`
	QuoteAssetID string `json:"quoteAssetId"`

	BasePrecision     fixedpoint.Value `json:"basePrecision"`
	QuotePrecision    fixedpoint.Value `json:"quotePrecision"`
	PricePrecision    fixedpoint.Value `json:"pricePrecision"`
	QuantityPrecision fixedpoint.Value `json:"quantityPrecision"`
	CostPrecision     fixedpoint.Value `json:"costPrecision"`

	TickSize         fixedpoint.Value `json:"tickSize"`
	MinQuantityLimit fixedpoint.Value `json:"minQuantityLimit"`
	MaxQuantityLimit fixedpoint.Value `json:"maxQuantityLimit"`

	OrderTypes []OrderTypeName `json:"orderTypes"`

	MarketEnabled        bool `json:"marketEnabled"`
	SpotTradingEnabled   bool `json:"spotTradingEnabled"`
	MarginTradingEnabled bool `json:"marginTradingEnabled"`
	CreateOrderEnabled   bool `json:"createOrderEnabled"`
	CancelOrderEnabled   bool `json:"cancelOrderEnabled"`
	AmendOrderEnabled    bool `json:"amendOrderEnabled"`

	// FeeGroupID is an integer in the spec and a string on the wire
	FeeGroupID strint.Int64 `json:"feeGroupId"`

	// derivatives
	ContractMultiplier    fixedpoint.Value `json:"contractMultiplier"`
	SettlementAssetSymbol string           `json:"settlementAssetSymbol"`
	UnderlyingBaseSymbol  string           `json:"underlyingBaseSymbol"`
	UnderlyingQuoteSymbol string           `json:"underlyingQuoteSymbol"`
	ExpiryDatetime        string           `json:"expiryDatetime"`
}

//go:generate requestgen -method GET -url "/trading-api/v1/markets" -type GetMarketsRequest -responseType []Market
type GetMarketsRequest struct {
	client requestgen.APIClient
}

func (c *RestClient) NewGetMarketsRequest() *GetMarketsRequest {
	return &GetMarketsRequest{client: c}
}

//go:generate requestgen -method GET -url "/trading-api/v1/markets/:symbol" -type GetMarketRequest -responseType .Market
type GetMarketRequest struct {
	client requestgen.APIClient

	symbol string `param:"symbol,slug,required"`
}

func (c *RestClient) NewGetMarketRequest(symbol string) *GetMarketRequest {
	return &GetMarketRequest{client: c, symbol: symbol}
}
