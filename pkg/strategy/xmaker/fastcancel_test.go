package xmaker

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFastCancel_InitializeAndBind_RequiresActiveOrderBook(t *testing.T) {
	c := &FastCancel{Enabled: true}
	s := &Strategy{}

	assert.NotPanics(t, func() {
		err := c.InitializeAndBind(nil, s)
		assert.Error(t, err)
	})
}
