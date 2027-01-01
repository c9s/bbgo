package bitfinex

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/bitfinex/bfxapi"
)

func TestStream_dispatchFundingEvents(t *testing.T) {
	const loan = `[2995442,"fUSD",1,1575291961000,1575295850000,820,0,"ACTIVE",null,null,null,0.002,7,1575282446000,1575295850000,0,0,null,0,null,0]`

	stream := NewStream(New("", ""))

	var got []string
	stream.OnFundingLoanSnapshotEvent(func(*bfxapi.FundingLoanSnapshotEvent) { got = append(got, "fls") })
	stream.OnFundingLoanUpdateEvent(func(e *bfxapi.FundingLoanUpdateEvent) { got = append(got, string(e.Type)) })
	stream.OnFundingCreditSnapshotEvent(func(*bfxapi.FundingCreditSnapshotEvent) { got = append(got, "fcs") })
	stream.OnFundingCreditUpdateEvent(func(e *bfxapi.FundingCreditUpdateEvent) { got = append(got, string(e.Type)) })
	stream.OnFundingTradeUpdateEvent(func(e *bfxapi.FundingTradeUpdateEvent) { got = append(got, string(e.Type)) })
	stream.OnFundingInfoEvent(func(*bfxapi.FundingInfoEvent) { got = append(got, "fiu") })
	stream.OnFundingTickerEvent(func(e *bfxapi.FundingTickerEvent) {
		assert.Equal(t, int64(234509), e.ChannelID)
		assert.Equal(t, int64(30), e.BidPeriod)
		assert.Equal(t, "5000", e.FRRAmountAvailable.String())
		got = append(got, "ticker")
	})

	for _, message := range []string{
		`[0,"fls",[` + loan + `]]`,
		`[0,"fln",` + loan + `]`,
		`[0,"flc",` + loan + `]`,
		`[0,"fcs",[` + loan + `]]`,
		`[0,"fcu",` + loan + `]`,
		`[0,"fte",[636854,"fUSD",1575282446000,41238905,-1000,0.002,7,null]]`,
		`[0,"fiu",["sym","fUSD",[0.0008,0,1.84,0]]]`,
		`{"event":"subscribed","channel":"ticker","chanId":234509,"symbol":"fUSD","currency":"USD"}`,
		`[234509,[0.0003,0.0002,30,3939629.6,0.00019,2,307776.1,-0.00005,-0.23,0.00019,100000,0.0003,0.0001,null,null,5000,1545390496657]]`,
	} {
		e, err := stream.parser.Parse([]byte(message))
		require.NoError(t, err, message)
		stream.dispatchEvent(e)
	}

	assert.Equal(t, []string{"fls", "fln", "flc", "fcs", "fcu", "fte", "fiu", "ticker"}, got)
}
