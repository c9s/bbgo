package backtest

import (
	"fmt"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

type FeeModeFunction func(order *types.Order, market *types.Market, feeRate fixedpoint.Value) (fee fixedpoint.Value, feeCurrency string)

func feeModeFunctionToken(order *types.Order, _ *types.Market, feeRate fixedpoint.Value) (fee fixedpoint.Value, feeCurrency string) {
	quoteQuantity := order.Quantity.Mul(order.Price)
	feeCurrency = FeeToken
	fee = quoteQuantity.Mul(feeRate)
	return fee, feeCurrency
}

func feeModeFunctionNative(order *types.Order, market *types.Market, feeRate fixedpoint.Value) (fee fixedpoint.Value, feeCurrency string) {
	switch order.Side {

	case types.SideTypeBuy:
		fee = order.Quantity.Mul(feeRate)
		feeCurrency = market.BaseCurrency

	case types.SideTypeSell:
		quoteQuantity := order.Quantity.Mul(order.Price)
		fee = quoteQuantity.Mul(feeRate)
		feeCurrency = market.QuoteCurrency

	}

	return fee, feeCurrency
}

func feeModeFunctionQuote(order *types.Order, market *types.Market, feeRate fixedpoint.Value) (fee fixedpoint.Value, feeCurrency string) {
	feeCurrency = market.QuoteCurrency
	quoteQuantity := order.Quantity.Mul(order.Price)
	fee = quoteQuantity.Mul(feeRate)
	return fee, feeCurrency
}

func getFeeModeFunction(feeMode bbgo.BacktestFeeMode) FeeModeFunction {
	switch feeMode {

	case bbgo.BacktestFeeModeNative:
		return feeModeFunctionNative

	case bbgo.BacktestFeeModeQuote:
		return feeModeFunctionQuote

	case bbgo.BacktestFeeModeToken:
		return feeModeFunctionToken

	default:
		return feeModeFunctionQuote
	}
}

// validateFeePerUnit rejects a negative fee per unit, and a fee per unit with a fee mode that does not charge
// the fee in the quote currency.
func validateFeePerUnit(feeMode bbgo.BacktestFeeMode, account bbgo.BacktestAccount) error {
	if account.MakerFeePerUnit.Sign() < 0 || account.TakerFeePerUnit.Sign() < 0 {
		return fmt.Errorf("backtest: makerFeePerUnit/takerFeePerUnit can not be negative")
	}

	if account.MakerFeePerUnit.IsZero() && account.TakerFeePerUnit.IsZero() {
		return nil
	}

	if feeMode != bbgo.BacktestFeeModeQuote {
		return fmt.Errorf("backtest: makerFeePerUnit/takerFeePerUnit require feeMode quote, got %s", feeMode)
	}

	return nil
}

// feePerUnit returns the fixed quote-currency fee of an order, charged per unit of base quantity.
func feePerUnit(order *types.Order, isMaker bool, makerFeePerUnit, takerFeePerUnit fixedpoint.Value) fixedpoint.Value {
	if isMaker {
		return order.Quantity.Mul(makerFeePerUnit)
	}
	return order.Quantity.Mul(takerFeePerUnit)
}
