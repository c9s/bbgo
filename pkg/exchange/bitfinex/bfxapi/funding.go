package bfxapi

import (
	"encoding/json"
	"strings"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/boolint"
)

type FundingService struct {
	*Client
}

type FundingInfoDetails struct {
	YieldLoan    fixedpoint.Value
	YieldLend    fixedpoint.Value
	DurationLoan float64
	DurationLend float64
}

// UnmarshalJSON parses the JSON array into the FundingInfoDetails struct fields.
func (d *FundingInfoDetails) UnmarshalJSON(data []byte) error {
	return parseJsonArray(data, d, 0)
}

// FundingOffer represents the funding offer details in the response.
type FundingOffer struct {
	ID          int64                      // offer ID
	Symbol      string                     // funding currency symbol
	CreatedAt   types.MillisecondTimestamp // creation timestamp
	UpdatedAt   types.MillisecondTimestamp // update timestamp
	Amount      fixedpoint.Value           // amount
	AmountOrig  fixedpoint.Value           // original amount
	OfferType   FundingOfferType           // offer type
	_           any
	_           any
	Flags       *int64             // flags
	OfferStatus FundingOfferStatus // offer status
	_           any
	_           any
	_           any
	Rate        fixedpoint.Value // rate
	Period      fixedpoint.Value // period in days
	Notify      *boolint.Value   // notify
	Hidden      *boolint.Value   // hidden
	_           any
	Renew       boolint.Value // auto renew
	Extra       any
}

// UnmarshalJSON parses the funding offer array into FundingOffer struct.
func (f *FundingOffer) UnmarshalJSON(data []byte) error {
	return parseJsonArray(data, f, 0)
}

// FundingOfferType represents the type of funding order for Bitfinex API.
type FundingOfferType string

const (
	FundingOfferTypeLimit       FundingOfferType = "LIMIT"       // Place an order at an explicit, static rate
	FundingOfferTypeFRRDeltaFix FundingOfferType = "FRRDELTAFIX" // Place an order at an implicit, static rate, relative to the FRR
	FundingOfferTypeFRRDeltaVar FundingOfferType = "FRRDELTAVAR" // Place an order at an implicit, dynamic rate, relative to the FRR
)

// String returns the string representation of the FundingOfferType.
func (t FundingOfferType) String() string {
	return string(t)
}

// FundingOfferStatus represents the status of a funding offer.
type FundingOfferStatus string

const (
	FundingOfferStatusActive          FundingOfferStatus = "ACTIVE"
	FundingOfferStatusPartiallyFilled FundingOfferStatus = "PARTIALLY FILLED"
	FundingOfferStatusExecuted        FundingOfferStatus = "EXECUTED"
	FundingOfferStatusCanceled        FundingOfferStatus = "CANCELED"
)

// Is returns true if the status is the given one. The exchange appends the details to the status
// of the filled offers, e.g. "EXECUTED at 0.0368% (57.9)".
func (s FundingOfferStatus) Is(status FundingOfferStatus) bool {
	return s == status || strings.HasPrefix(string(s), string(status)+" ")
}

// FundingOfferFlagHidden hides the offer from the funding book
const FundingOfferFlagHidden int64 = 64

// String returns the string representation of the FundingOfferStatus.
func (s FundingOfferStatus) String() string {
	return string(s)
}

type PublicFundingTrade struct {
	// ID of the trade
	ID int64

	// CreatedAt is the Millisecond epoch timestamp
	CreatedAt types.MillisecondTimestamp

	// Amount is How much was bought (positive) or sold (negative)
	Amount fixedpoint.Value

	Rate fixedpoint.Value

	Period int
}

// FundingTrade represents a single funding trade returned by Bitfinex.
type FundingTrade struct {
	ID        int64
	Currency  string
	CreatedAt types.MillisecondTimestamp
	OfferID   int64
	Amount    fixedpoint.Value
	Rate      fixedpoint.Value
	Period    int
	Maker     *int // 1 if the offer was the maker, otherwise null
}

// UnmarshalJSON parses the JSON array into the FundingTrade struct fields.
func (t *FundingTrade) UnmarshalJSON(data []byte) error {
	return parseJsonArray(data, t, 0)
}

// FundingSide is the side of the user in a funding loan or credit
type FundingSide int

const (
	FundingSideLender   FundingSide = 1
	FundingSideBoth     FundingSide = 0
	FundingSideBorrower FundingSide = -1
)

// the credits have one more field than the loans, the position pair
const (
	fundingLoanFields   = 21
	fundingCreditFields = 22
)

// FundingLoan is an entry of the funding loans or the funding credits, active or closed. Both have the same fields,
// except that a credit ends with the pair of the position that uses the funding.
type FundingLoan struct {
	ID        int64
	Symbol    string
	Side      FundingSide
	CreatedAt types.MillisecondTimestamp
	UpdatedAt types.MillisecondTimestamp
	Amount    fixedpoint.Value
	Flags     any
	Status    string // ACTIVE, or CLOSED in the history, e.g. "CLOSED (expired)"
	RateType  string // FIXED or VAR, could be empty in the history
	_         any
	_         any
	Rate      fixedpoint.Value // daily rate
	Period    int              // period in days

	OpenedAt     *types.MillisecondTimestamp
	LastPayoutAt *types.MillisecondTimestamp
	Notify       *boolint.Value
	Hidden       *boolint.Value
	_            any
	Renew        *boolint.Value
	RateReal     *fixedpoint.Value // the calculated rate of the FRR based funding, null for a fixed rate
	NoClose      *boolint.Value

	PositionPair string // the pair of the position that uses the funding, empty for a loan
}

// UnmarshalJSON parses the JSON array into the FundingLoan struct fields.
func (l *FundingLoan) UnmarshalJSON(data []byte) error {
	var raws []json.RawMessage
	if err := json.Unmarshal(data, &raws); err != nil {
		return err
	}

	if len(raws) == fundingLoanFields {
		raws = append(raws, json.RawMessage("null")) // a loan has no position pair
	}

	// drop the fields added in the future, otherwise they're logged for every entry
	return parseRawArray(raws[:min(len(raws), fundingCreditFields)], l, 0)
}
