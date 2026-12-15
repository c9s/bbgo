package krakenfuturesapi

import (
	"time"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command GetRequest requestgen -method GET

// PositionSide is the side of an open position.
type PositionSide string

const (
	PositionSideLong  PositionSide = "long"
	PositionSideShort PositionSide = "short"
)

// OpenPosition is an entry of /openpositions. Size is always positive; Side gives the direction.
// A position is either isolated (MaxFixedLeverage set) or cross.
type OpenPosition struct {
	Symbol            string           `json:"symbol"`
	Side              PositionSide     `json:"side"`
	Size              fixedpoint.Value `json:"size"`
	Price             fixedpoint.Value `json:"price"`
	FillTime          *time.Time       `json:"fillTime"`
	UnrealizedPnl     fixedpoint.Value `json:"unrealizedPnl"`
	UnrealizedFunding fixedpoint.Value `json:"unrealizedFunding"`
	PnlCurrency       string           `json:"pnlCurrency"`
	MaxFixedLeverage  fixedpoint.Value `json:"maxFixedLeverage"`
	CrossMaxLeverage  fixedpoint.Value `json:"crossMaxLeverage"`
}

type OpenPositionsResponse struct {
	APIResponse
	OpenPositions []OpenPosition `json:"openPositions"`
}

//go:generate GetRequest -url "/derivatives/api/v3/openpositions" -type GetOpenPositionsRequest -responseType .OpenPositionsResponse
type GetOpenPositionsRequest struct {
	client requestgen.AuthenticatedAPIClient
}

func (c *RestClient) NewGetOpenPositionsRequest() *GetOpenPositionsRequest {
	return &GetOpenPositionsRequest{client: c}
}

// LeveragePreference is the max leverage of a symbol, in a margin mode.
type LeveragePreference struct {
	Symbol      string           `json:"symbol"`
	MaxLeverage fixedpoint.Value `json:"maxLeverage"`
	MarginMode  MarginMode       `json:"marginMode"`
}

type LeveragePreferencesResponse struct {
	APIResponse
	LeveragePreferences []LeveragePreference `json:"leveragePreferences"`
}

//go:generate GetRequest -url "/derivatives/api/v3/leveragepreferences" -type GetLeveragePreferencesRequest -responseType .LeveragePreferencesResponse
type GetLeveragePreferencesRequest struct {
	client requestgen.AuthenticatedAPIClient
}

func (c *RestClient) NewGetLeveragePreferencesRequest() *GetLeveragePreferencesRequest {
	return &GetLeveragePreferencesRequest{client: c}
}

// SetLeveragePreferenceRequest sets the max leverage of a symbol. Without maxLeverage the
// preference is removed and the position is margined cross at the default leverage. marginMode
// defaults to isolated.
//
//go:generate requestgen -method PUT -url "/derivatives/api/v3/leveragepreferences" -type SetLeveragePreferenceRequest -responseType .APIResponse
type SetLeveragePreferenceRequest struct {
	client requestgen.AuthenticatedAPIClient

	symbol      string      `param:"symbol,required"`
	maxLeverage *string     `param:"maxLeverage"`
	marginMode  *MarginMode `param:"marginMode"`
}

func (c *RestClient) NewSetLeveragePreferenceRequest(symbol string) *SetLeveragePreferenceRequest {
	return &SetLeveragePreferenceRequest{client: c, symbol: symbol}
}
