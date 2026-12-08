package binance

import (
	"fmt"
	"testing"

	"github.com/c9s/requestgen"
	"github.com/stretchr/testify/assert"
)

func TestIsBinanceErrorCode(t *testing.T) {
	errResp := &requestgen.ErrResponse{
		Response: &requestgen.Response{Body: []byte(`{"code":-3086,"msg":"Margin User Data Stream has been migrated."}`)},
	}

	assert.True(t, isBinanceErrorCode(errResp, -3086))
	assert.True(t, isBinanceErrorCode(fmt.Errorf("failed to fetch listenToken: %w", errResp), -3086), "wrapped error")
	assert.False(t, isBinanceErrorCode(errResp, -3045))
	assert.False(t, isBinanceErrorCode(fmt.Errorf("plain error"), -3086))
	assert.False(t, isBinanceErrorCode(nil, -3086))
}
