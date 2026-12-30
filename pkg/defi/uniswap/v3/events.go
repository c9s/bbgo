package v3

import (
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
)

// swapEvents maps the topic of every known Swap event shape to its definition.
// Uniswap and PancakeSwap emit different ones, and the wrong topic does not
// fail: it simply never matches.
var swapEvents = map[common.Hash]abi.Event{
	poolABI.Events["Swap"].ID:             poolABI.Events["Swap"],
	pancakePoolEventABI.Events["Swap"].ID: pancakePoolEventABI.Events["Swap"],
}

// SwapTopics returns the topics of the Swap event shapes, for a log filter.
func SwapTopics() []common.Hash {
	return []common.Hash{
		poolABI.Events["Swap"].ID,
		pancakePoolEventABI.Events["Swap"].ID,
	}
}

// SwapEvent is one decoded pool Swap event.
type SwapEvent struct {
	Pool      common.Address
	Sender    common.Address
	Recipient common.Address

	// Amount0 and Amount1 are the pool's own deltas in raw base units: positive
	// went into the pool, fee included, and negative left it.
	Amount0 *big.Int
	Amount1 *big.Int

	// SqrtPriceX96, Liquidity and Tick are the pool state after the swap.
	SqrtPriceX96 *big.Int
	Liquidity    *big.Int
	Tick         int32

	// ProtocolFee0 and ProtocolFee1 are what the protocol took of this swap's
	// fee. Only PancakeSwap reports them; they are nil for Uniswap.
	ProtocolFee0 *big.Int
	ProtocolFee1 *big.Int
}

// IsSwapLog reports whether the log is a Swap event of a known shape.
func IsSwapLog(entry *ethtypes.Log) bool {
	if len(entry.Topics) == 0 {
		return false
	}

	_, ok := swapEvents[entry.Topics[0]]

	return ok
}

// DecodeSwap decodes a pool Swap event, in the Uniswap or the PancakeSwap shape.
func DecodeSwap(entry *ethtypes.Log) (*SwapEvent, error) {
	if !IsSwapLog(entry) {
		return nil, fmt.Errorf("the log is not a v3 Swap event")
	}

	if len(entry.Topics) != 3 {
		return nil, fmt.Errorf("the Swap event has %d topics, expected 3", len(entry.Topics))
	}

	values, err := swapEvents[entry.Topics[0]].Inputs.NonIndexed().Unpack(entry.Data)
	if err != nil {
		return nil, fmt.Errorf("failed to decode the Swap event: %w", err)
	}

	// both shapes start with the same five fields
	fields := make([]*big.Int, 5)
	for i := range fields {
		if fields[i], err = asBig(values, i); err != nil {
			return nil, fmt.Errorf("failed to decode the Swap event: %w", err)
		}
	}

	event := &SwapEvent{
		Pool:         entry.Address,
		Sender:       common.BytesToAddress(entry.Topics[1].Bytes()),
		Recipient:    common.BytesToAddress(entry.Topics[2].Bytes()),
		Amount0:      fields[0],
		Amount1:      fields[1],
		SqrtPriceX96: fields[2],
		Liquidity:    fields[3],
		Tick:         int32(fields[4].Int64()), //nolint:gosec // an int24 on chain
	}

	if len(values) == 7 {
		if event.ProtocolFee0, err = asBig(values, 5); err != nil {
			return nil, fmt.Errorf("failed to decode the Swap event: %w", err)
		}

		if event.ProtocolFee1, err = asBig(values, 6); err != nil {
			return nil, fmt.Errorf("failed to decode the Swap event: %w", err)
		}
	}

	return event, nil
}
