package maxapi

import (
	v3 "github.com/c9s/bbgo/pkg/exchange/max/maxapi/v3"
)

// The REST types live in the v3 package, which is the MAX REST API layer.
// The aliases below keep the old maxapi names working; new code should use v3.

// WalletType is an alias of v3.WalletType.
//
// Deprecated: use v3.WalletType.
type WalletType = v3.WalletType

// These constants are aliases of v3.WalletTypeSpot and v3.WalletTypeMargin.
//
// Deprecated: use v3.WalletTypeSpot and v3.WalletTypeMargin.
const (
	WalletTypeSpot   = v3.WalletTypeSpot
	WalletTypeMargin = v3.WalletTypeMargin
)

// OrderByType is an alias of v3.OrderByType.
//
// Deprecated: use v3.OrderByType.
type OrderByType = v3.OrderByType

// These constants are aliases of the v3.OrderBy* constants.
//
// Deprecated: use the v3.OrderBy* constants.
const (
	OrderByAsc           = v3.OrderByAsc
	OrderByDesc          = v3.OrderByDesc
	OrderByAscUpdatedAt  = v3.OrderByAscUpdatedAt
	OrderByDescUpdatedAt = v3.OrderByDescUpdatedAt
)

// OrderStateToQuery is unused.
//
// Deprecated: no endpoint takes it.
type OrderStateToQuery int

// All, Active and Closed are unused.
//
// Deprecated: no endpoint takes them.
const (
	All = iota
	Active
	Closed
)

// OrderState is an alias of v3.OrderState.
//
// Deprecated: use v3.OrderState.
type OrderState = v3.OrderState

// These constants are aliases of the v3.OrderState* constants.
//
// Deprecated: use the v3.OrderState* constants.
const (
	OrderStateDone       = v3.OrderStateDone
	OrderStateCancel     = v3.OrderStateCancel
	OrderStateWait       = v3.OrderStateWait
	OrderStateConvert    = v3.OrderStateConvert
	OrderStateFinalizing = v3.OrderStateFinalizing
	OrderStateFailed     = v3.OrderStateFailed
)

// IsFilledOrderState reports whether the state means the order is fully executed.
//
// Deprecated: use v3.IsFilledOrderState.
func IsFilledOrderState(state OrderState) bool {
	return v3.IsFilledOrderState(state)
}

// OrderType is an alias of v3.OrderType.
//
// Deprecated: use v3.OrderType.
type OrderType = v3.OrderType

// These constants are aliases of the v3.OrderType* constants.
//
// Deprecated: use the v3.OrderType* constants.
const (
	OrderTypeMarket     = v3.OrderTypeMarket
	OrderTypeLimit      = v3.OrderTypeLimit
	OrderTypePostOnly   = v3.OrderTypePostOnly
	OrderTypeStopLimit  = v3.OrderTypeStopLimit
	OrderTypeStopMarket = v3.OrderTypeStopMarket
	OrderTypeIOCLimit   = v3.OrderTypeIOCLimit
)

// Order is an alias of v3.Order.
//
// Deprecated: use v3.Order.
type Order = v3.Order

// Account is an alias of v3.Account.
//
// Deprecated: use v3.Account.
type Account = v3.Account

// UserBank is an alias of v3.UserBank.
//
// Deprecated: use v3.UserBank.
type UserBank = v3.UserBank

// UserInfo is an alias of v3.UserInfo.
//
// Deprecated: use v3.UserInfo.
type UserInfo = v3.UserInfo

// VipLevelSettings is an alias of v3.VipLevelSettings.
//
// Deprecated: use v3.VipLevelSettings.
type VipLevelSettings = v3.VipLevelSettings

// VipLevel is an alias of v3.VipLevel.
//
// Deprecated: use v3.VipLevel.
type VipLevel = v3.VipLevel

// ErrorField is an alias of v3.ErrorField.
//
// Deprecated: use v3.ErrorField.
type ErrorField = v3.ErrorField

// ErrorResponse is an alias of v3.ErrorResponse.
//
// Deprecated: use v3.ErrorResponse.
type ErrorResponse = v3.ErrorResponse

// ToErrorResponse is v3.ToErrorResponse.
//
// Deprecated: use v3.ToErrorResponse.
var ToErrorResponse = v3.ToErrorResponse

// SignPayload signs a WebSocket auth payload.
//
// Deprecated: use v3.SignPayload.
func SignPayload(payload string, secret string) string {
	return v3.SignPayload(payload, secret)
}
