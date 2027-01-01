package bfxapi

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParser_ParseFundingLoansAndCredits(t *testing.T) {
	// the examples of https://docs.bitfinex.com/reference/ws-auth-funding-loans
	// and https://docs.bitfinex.com/reference/ws-auth-funding-credits
	const loan = `[2995442,"fUSD",-1,1575291961000,1575295850000,820,0,"ACTIVE",null,null,null,0.002,7,1575282446000,1575295850000,0,0,null,0,null,0]`
	const used = `[26223578,"fUST",1,1575052261000,1575296187000,350,0,"ACTIVE",null,null,null,0,30,1575052261000,1575293487000,0,0,null,0,null,0,"tBTCUST"]`

	assertLoan := func(t *testing.T, l FundingLoan) {
		assert.Equal(t, int64(2995442), l.ID)
		assert.Equal(t, "fUSD", l.Symbol)
		assert.Equal(t, FundingSideBorrower, l.Side)
		assert.Equal(t, "820", l.Amount.String())
		assert.Equal(t, "0.002", l.Rate.String())
		assert.Equal(t, 7, l.Period)
		assert.Equal(t, int64(1575282446000), l.OpenedAt.Time().UnixMilli())
		assert.Nil(t, l.RateReal)
		assert.Empty(t, l.PositionPair)
	}

	assertCredit := func(t *testing.T, c FundingLoan) {
		assert.Equal(t, int64(26223578), c.ID)
		assert.Equal(t, FundingSideLender, c.Side)
		assert.Equal(t, 30, c.Period)
		assert.Equal(t, "tBTCUST", c.PositionPair)
	}

	parse := func(t *testing.T, name StreamName, payload string) any {
		msg, err := NewParser().Parse([]byte(fmt.Sprintf(`[0,%q,%s]`, name, payload)))
		require.NoError(t, err)
		return msg
	}

	t.Run("loan snapshot", func(t *testing.T) {
		e, ok := parse(t, StreamFundingLoanSnapshot, "["+loan+"]").(*FundingLoanSnapshotEvent)
		require.True(t, ok)
		require.Len(t, e.Loans, 1)
		assertLoan(t, e.Loans[0])
	})

	t.Run("credit snapshot", func(t *testing.T) {
		e, ok := parse(t, StreamFundingCreditSnapshot, "["+used+"]").(*FundingCreditSnapshotEvent)
		require.True(t, ok)
		require.Len(t, e.Credits, 1)
		assertCredit(t, e.Credits[0])
	})

	t.Run("snapshot drops the incorrect entries", func(t *testing.T) {
		e, ok := parse(t, StreamFundingLoanSnapshot, `[[1,"fUSD"],`+loan+`]`).(*FundingLoanSnapshotEvent)
		require.True(t, ok)
		require.Len(t, e.Loans, 1)
		assertLoan(t, e.Loans[0])
	})

	t.Run("empty snapshot", func(t *testing.T) {
		e, ok := parse(t, StreamFundingLoanSnapshot, `[]`).(*FundingLoanSnapshotEvent)
		require.True(t, ok)
		assert.Empty(t, e.Loans)
	})

	for _, name := range []StreamName{StreamFundingLoanNew, StreamFundingLoanUpdate, StreamFundingLoanClose} {
		t.Run(string(name), func(t *testing.T) {
			e, ok := parse(t, name, loan).(*FundingLoanUpdateEvent)
			require.True(t, ok)
			assert.Equal(t, name, e.Type)
			assertLoan(t, e.Loan)
		})
	}

	for _, name := range []StreamName{StreamFundingCreditNew, StreamFundingCreditUpdate, StreamFundingCreditClose} {
		t.Run(string(name), func(t *testing.T) {
			e, ok := parse(t, name, used).(*FundingCreditUpdateEvent)
			require.True(t, ok)
			assert.Equal(t, name, e.Type)
			assertCredit(t, e.Credit)
		})
	}

	t.Run("incorrect update", func(t *testing.T) {
		_, err := NewParser().Parse([]byte(`[0,"fln",[1,"fUSD"]]`))
		assert.ErrorContains(t, err, "failed to parse funding loan update")
	})
}

func TestParser_ParseFundingTradeUpdate(t *testing.T) {
	// the layout of https://docs.bitfinex.com/reference/ws-auth-funding-trades
	for _, name := range []StreamName{StreamFundingTradeExecuted, StreamFundingTradeUpdate} {
		for maker, expected := range map[string]bool{"null": false, "1": true} {
			t.Run(string(name)+" maker "+maker, func(t *testing.T) {
				msg, err := NewParser().Parse([]byte(fmt.Sprintf(
					`[0,%q,[636854,"fUSD",1575282446000,41238905,-1000,0.002,7,%s]]`, name, maker)))
				require.NoError(t, err)

				e, ok := msg.(*FundingTradeUpdateEvent)
				require.True(t, ok)
				assert.Equal(t, name, e.Type)
				assert.Equal(t, int64(636854), e.Trade.ID)
				assert.Equal(t, "fUSD", e.Trade.Currency)
				assert.Equal(t, int64(41238905), e.Trade.OfferID)
				assert.Equal(t, "-1000", e.Trade.Amount.String())
				assert.Equal(t, "0.002", e.Trade.Rate.String())
				assert.Equal(t, 7, e.Trade.Period)
				assert.Equal(t, expected, e.Trade.Maker != nil && *e.Trade.Maker == 1)
			})
		}
	}
}

func TestParser_ParseFundingInfoWithNull(t *testing.T) {
	// the exchange sends null for the values that are not calculated yet
	msg, err := NewParser().Parse([]byte(`[0,"fiu",["sym","fUSD",[null,0.0002,null,2]]]`))
	require.NoError(t, err)

	e, ok := msg.(*FundingInfoEvent)
	require.True(t, ok)
	assert.True(t, e.Info.YieldLoan.IsZero())
	assert.Equal(t, "0.0002", e.Info.YieldLend.String())
}
