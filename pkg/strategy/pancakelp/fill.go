package pancakelp

import (
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/c9s/bbgo/pkg/chain/evm/token"
	v3 "github.com/c9s/bbgo/pkg/defi/uniswap/v3"
	"github.com/c9s/bbgo/pkg/types"
)

// Market is the traded pair together with how the pool sorted it.
type Market struct {
	Base  token.Token
	Quote token.Token

	BaseIsToken0 bool
}

// orient converts a pair of pool amounts into base and quote.
func (m Market) orient(amount0, amount1 *big.Int) (base, quote *big.Int) {
	if m.BaseIsToken0 {
		return amount0, amount1
	}

	return amount1, amount0
}

// price converts a pool price into quote per base.
func (m Market) price(sqrtPriceX96 *big.Int) float64 {
	if m.BaseIsToken0 {
		price, _ := v3.SqrtPriceX96ToPrice(sqrtPriceX96, m.Base.Decimals, m.Quote.Decimals).Float64()
		return price
	}

	price, _ := v3.SqrtPriceX96ToPrice(sqrtPriceX96, m.Quote.Decimals, m.Base.Decimals).Float64()
	if price == 0 {
		return 0
	}

	return 1 / price
}

func (m Market) String() string {
	return m.Base.Symbol + "/" + m.Quote.Symbol
}

// Fill is what our position traded in one swap, seen from our side: a buy means
// the position received the base token. Amounts are positive raw base units.
type Fill struct {
	Market Market

	Side        types.SideType
	BaseAmount  *big.Int
	QuoteAmount *big.Int

	// FeeAmount is the estimated fee earned, in FeeToken, on top of the amounts.
	FeeAmount *big.Int
	FeeToken  token.Token

	Time     time.Time
	Block    uint64
	TxHash   common.Hash
	LogIndex uint
	TxURL    string
}

// Price is the average price of the fill in quote per base, without the fee.
func (f *Fill) Price() float64 {
	price, _ := v3.PriceRatio(f.BaseAmount, f.QuoteAmount, f.Market.Base.Decimals, f.Market.Quote.Decimals).Float64()
	return price
}

func (f *Fill) String() string {
	return fmt.Sprintf("LP FILL %s %s %s %s @ %.8f (%s %s), fee ~%s %s, block %d %s",
		f.Market, f.Side,
		f.Market.Base.FormatRaw(f.BaseAmount), f.Market.Base.Symbol, f.Price(),
		f.Market.Quote.FormatRaw(f.QuoteAmount), f.Market.Quote.Symbol,
		f.FeeToken.FormatRaw(f.FeeAmount), f.FeeToken.Symbol,
		f.Block, f.TxURL)
}

func newFill(m Market, fill v3.PositionFill) *Fill {
	base, quote := m.orient(fill.Amount0, fill.Amount1)
	feeBase, feeQuote := m.orient(fill.Fee0, fill.Fee1)

	out := &Fill{
		Market:      m,
		Side:        types.SideTypeBuy,
		BaseAmount:  new(big.Int).Abs(base),
		QuoteAmount: new(big.Int).Abs(quote),
		FeeAmount:   feeBase,
		FeeToken:    m.Base,
	}

	if quote.Sign() > 0 {
		out.Side = types.SideTypeSell
		out.FeeAmount, out.FeeToken = feeQuote, m.Quote
	}

	return out
}
