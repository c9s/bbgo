package bfxapi

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// the entries are the examples of the API documents
func TestFundingLoan_UnmarshalJSON(t *testing.T) {
	var credits []FundingLoan
	require.NoError(t, json.Unmarshal([]byte(`[[26222883,"fUST",1,1574013661000,1574079687000,350,null,"ACTIVE","FIXED",
		null,null,0.0024,2,1574013661000,1574078487000,0,null,null,0,null,0,"tBTCUST"]]`), &credits))
	require.Len(t, credits, 1)

	c := credits[0]
	assert.Equal(t, int64(26222883), c.ID)
	assert.Equal(t, "fUST", c.Symbol)
	assert.Equal(t, FundingSideLender, c.Side)
	assert.Equal(t, "350", c.Amount.String())
	assert.Equal(t, "ACTIVE", c.Status)
	assert.Equal(t, "0.0024", c.Rate.String())
	assert.Equal(t, 2, c.Period)
	assert.Equal(t, int64(1574013661000), c.OpenedAt.Time().UnixMilli())

	// a loan has no position pair at the end
	var loans []FundingLoan
	require.NoError(t, json.Unmarshal([]byte(`[[2995368,"fUST",0,1574077517000,1574077517000,100,null,"ACTIVE","FIXED",
		null,null,0.0024,2,1574077517000,1574077517000,0,null,null,0,null,0]]`), &loans))
	require.Len(t, loans, 1)
	assert.Equal(t, FundingSideBoth, loans[0].Side)
	assert.Equal(t, "100", loans[0].Amount.String())
	assert.Equal(t, "0.0024", loans[0].Rate.String())
}
