package v3

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	log "github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/chain/evm"
	"github.com/c9s/bbgo/pkg/chain/evm/multicall"
)

// ErrNoLiquidity is returned when there is nothing to mint or to withdraw.
var ErrNoLiquidity = errors.New("no liquidity")

// positionDeadline bounds how late a pending mint or withdrawal may still be
// mined. It is longer than the transaction layer's own default timeout, so a
// transaction the sender still waits for cannot expire.
const positionDeadline = 20 * time.Minute

const positionManagerABIJSON = `[
  {"inputs":[{"name":"owner","type":"address"}],
   "name":"balanceOf","outputs":[{"type":"uint256"}],"stateMutability":"view","type":"function"},
  {"inputs":[{"name":"owner","type":"address"},{"name":"index","type":"uint256"}],
   "name":"tokenOfOwnerByIndex","outputs":[{"type":"uint256"}],"stateMutability":"view","type":"function"},
  {"inputs":[{"name":"tokenId","type":"uint256"}],
   "name":"ownerOf","outputs":[{"type":"address"}],"stateMutability":"view","type":"function"},
  {"inputs":[{"name":"tokenId","type":"uint256"}],"name":"positions","outputs":[
    {"name":"nonce","type":"uint96"},
    {"name":"operator","type":"address"},
    {"name":"token0","type":"address"},
    {"name":"token1","type":"address"},
    {"name":"fee","type":"uint24"},
    {"name":"tickLower","type":"int24"},
    {"name":"tickUpper","type":"int24"},
    {"name":"liquidity","type":"uint128"},
    {"name":"feeGrowthInside0LastX128","type":"uint256"},
    {"name":"feeGrowthInside1LastX128","type":"uint256"},
    {"name":"tokensOwed0","type":"uint128"},
    {"name":"tokensOwed1","type":"uint128"}],"stateMutability":"view","type":"function"},
  {"inputs":[{"components":[
    {"name":"token0","type":"address"},
    {"name":"token1","type":"address"},
    {"name":"fee","type":"uint24"},
    {"name":"tickLower","type":"int24"},
    {"name":"tickUpper","type":"int24"},
    {"name":"amount0Desired","type":"uint256"},
    {"name":"amount1Desired","type":"uint256"},
    {"name":"amount0Min","type":"uint256"},
    {"name":"amount1Min","type":"uint256"},
    {"name":"recipient","type":"address"},
    {"name":"deadline","type":"uint256"}],
    "name":"params","type":"tuple"}],
   "name":"mint","outputs":[
    {"name":"tokenId","type":"uint256"},
    {"name":"liquidity","type":"uint128"},
    {"name":"amount0","type":"uint256"},
    {"name":"amount1","type":"uint256"}],"stateMutability":"payable","type":"function"},
  {"inputs":[{"components":[
    {"name":"tokenId","type":"uint256"},
    {"name":"liquidity","type":"uint128"},
    {"name":"amount0Min","type":"uint256"},
    {"name":"amount1Min","type":"uint256"},
    {"name":"deadline","type":"uint256"}],
    "name":"params","type":"tuple"}],
   "name":"decreaseLiquidity","outputs":[
    {"name":"amount0","type":"uint256"},
    {"name":"amount1","type":"uint256"}],"stateMutability":"payable","type":"function"},
  {"inputs":[{"components":[
    {"name":"tokenId","type":"uint256"},
    {"name":"recipient","type":"address"},
    {"name":"amount0Max","type":"uint128"},
    {"name":"amount1Max","type":"uint128"}],
    "name":"params","type":"tuple"}],
   "name":"collect","outputs":[
    {"name":"amount0","type":"uint256"},
    {"name":"amount1","type":"uint256"}],"stateMutability":"payable","type":"function"},
  {"inputs":[{"name":"data","type":"bytes[]"}],
   "name":"multicall","outputs":[{"name":"results","type":"bytes[]"}],"stateMutability":"payable","type":"function"},
  {"anonymous":false,"inputs":[
    {"indexed":true,"name":"tokenId","type":"uint256"},
    {"indexed":false,"name":"liquidity","type":"uint128"},
    {"indexed":false,"name":"amount0","type":"uint256"},
    {"indexed":false,"name":"amount1","type":"uint256"}],"name":"IncreaseLiquidity","type":"event"},
  {"anonymous":false,"inputs":[
    {"indexed":true,"name":"tokenId","type":"uint256"},
    {"indexed":false,"name":"liquidity","type":"uint128"},
    {"indexed":false,"name":"amount0","type":"uint256"},
    {"indexed":false,"name":"amount1","type":"uint256"}],"name":"DecreaseLiquidity","type":"event"},
  {"anonymous":false,"inputs":[
    {"indexed":true,"name":"tokenId","type":"uint256"},
    {"indexed":false,"name":"recipient","type":"address"},
    {"indexed":false,"name":"amount0","type":"uint256"},
    {"indexed":false,"name":"amount1","type":"uint256"}],"name":"Collect","type":"event"}
]`

var positionManagerABI = mustParseABI(positionManagerABIJSON)

type mintParams struct {
	Token0         common.Address
	Token1         common.Address
	Fee            *big.Int
	TickLower      *big.Int
	TickUpper      *big.Int
	Amount0Desired *big.Int
	Amount1Desired *big.Int
	Amount0Min     *big.Int
	Amount1Min     *big.Int
	Recipient      common.Address
	Deadline       *big.Int
}

type decreaseLiquidityParams struct {
	TokenID    *big.Int `abi:"tokenId"`
	Liquidity  *big.Int
	Amount0Min *big.Int
	Amount1Min *big.Int
	Deadline   *big.Int
}

type collectParams struct {
	TokenID    *big.Int `abi:"tokenId"`
	Recipient  common.Address
	Amount0Max *big.Int
	Amount1Max *big.Int
}

// Position is one liquidity position, an NFT of the position manager.
type Position struct {
	TokenID *big.Int

	Token0 common.Address
	Token1 common.Address
	Fee    uint32

	TickLower int32
	TickUpper int32

	Liquidity *big.Int
}

// SqrtRange returns the sqrt prices of the two ends of the position.
func (p *Position) SqrtRange() (lower, upper *big.Int, err error) {
	return sqrtRange(p.TickLower, p.TickUpper)
}

// Amounts returns what the position holds at a pool price, without its fees.
func (p *Position) Amounts(sqrtPriceX96 *big.Int) (amount0, amount1 *big.Int, err error) {
	lower, upper, err := p.SqrtRange()
	if err != nil {
		return nil, nil, err
	}

	amount0, amount1 = AmountsForLiquidity(sqrtPriceX96, lower, upper, p.Liquidity)

	return amount0, amount1, nil
}

func (p *Position) String() string {
	return fmt.Sprintf("position #%s fee=%.2f%% ticks=[%d, %d] liquidity=%s",
		p.TokenID, FeeTierFraction(p.Fee)*100, p.TickLower, p.TickUpper, p.Liquidity)
}

func sqrtRange(tickLower, tickUpper int32) (lower, upper *big.Int, err error) {
	if tickLower >= tickUpper {
		return nil, nil, fmt.Errorf("invalid tick range [%d, %d]", tickLower, tickUpper)
	}

	if lower, err = SqrtRatioAtTick(tickLower); err != nil {
		return nil, nil, err
	}

	if upper, err = SqrtRatioAtTick(tickUpper); err != nil {
		return nil, nil, err
	}

	return lower, upper, nil
}

// PositionManagerAddress is the address that must be approved before minting,
// and the one emitting the liquidity events.
func (c *Client) PositionManagerAddress() common.Address {
	return c.deployment.PositionManager
}

func (c *Client) requirePositionManager() (common.Address, error) {
	if c.deployment.PositionManager == (common.Address{}) {
		return common.Address{}, fmt.Errorf("the position manager address of the %s deployment is not configured",
			c.deployment.Name)
	}

	return c.deployment.PositionManager, nil
}

// Position reads one position. blockNumber selects the block to read it at, nil
// is the latest one.
func (c *Client) Position(ctx context.Context, tokenID, blockNumber *big.Int) (*Position, error) {
	manager, err := c.requirePositionManager()
	if err != nil {
		return nil, err
	}

	values, err := callAt(ctx, c.caller, positionManagerABI, manager, blockNumber, "positions", tokenID)
	if err != nil {
		return nil, err
	}

	return decodePosition(tokenID, values)
}

func decodePosition(tokenID *big.Int, values []any) (*Position, error) {
	position := &Position{TokenID: tokenID}

	var err error
	if position.Token0, err = asAddress(values, 2); err != nil {
		return nil, err
	}

	if position.Token1, err = asAddress(values, 3); err != nil {
		return nil, err
	}

	numbers := make([]*big.Int, 4)
	for i := range numbers {
		if numbers[i], err = asBig(values, 4+i); err != nil {
			return nil, err
		}
	}

	position.Fee = uint32(numbers[0].Uint64())     //nolint:gosec // a uint24 on chain
	position.TickLower = int32(numbers[1].Int64()) //nolint:gosec // an int24 on chain
	position.TickUpper = int32(numbers[2].Int64()) //nolint:gosec // an int24 on chain
	position.Liquidity = numbers[3]

	return position, nil
}

// PositionOwner returns the owner of a position.
func (c *Client) PositionOwner(ctx context.Context, tokenID *big.Int) (common.Address, error) {
	manager, err := c.requirePositionManager()
	if err != nil {
		return common.Address{}, err
	}

	values, err := call(ctx, c.caller, positionManagerABI, manager, "ownerOf", tokenID)
	if err != nil {
		return common.Address{}, err
	}

	return asAddress(values, 0)
}

// PositionsOf lists every position of an owner, the withdrawn ones included:
// a position with no liquidity stays an NFT until it is burned.
func (c *Client) PositionsOf(ctx context.Context, owner common.Address) ([]*Position, error) {
	manager, err := c.requirePositionManager()
	if err != nil {
		return nil, err
	}

	values, err := call(ctx, c.caller, positionManagerABI, manager, "balanceOf", owner)
	if err != nil {
		return nil, err
	}

	count, err := asBig(values, 0)
	if err != nil {
		return nil, err
	}

	indexes := make([][]any, 0, count.Uint64())
	for i := uint64(0); i < count.Uint64(); i++ {
		indexes = append(indexes, []any{owner, new(big.Int).SetUint64(i)})
	}

	idValues, err := c.batchPositionManager(ctx, manager, "tokenOfOwnerByIndex", indexes)
	if err != nil {
		return nil, err
	}

	ids := make([][]any, 0, len(idValues))
	for _, v := range idValues {
		id, err := asBig(v, 0)
		if err != nil {
			return nil, err
		}

		ids = append(ids, []any{id})
	}

	positionValues, err := c.batchPositionManager(ctx, manager, "positions", ids)
	if err != nil {
		return nil, err
	}

	positions := make([]*Position, 0, len(ids))
	for i, v := range positionValues {
		position, err := decodePosition(ids[i][0].(*big.Int), v)
		if err != nil {
			return nil, err
		}

		positions = append(positions, position)
	}

	return positions, nil
}

func (c *Client) batchPositionManager(
	ctx context.Context, manager common.Address, method string, argsList [][]any,
) ([][]any, error) {
	if len(argsList) == 0 {
		return nil, nil
	}

	calls := make([]multicall.Call, 0, len(argsList))
	for _, args := range argsList {
		data, err := positionManagerABI.Pack(method, args...)
		if err != nil {
			return nil, err
		}

		calls = append(calls, multicall.Call{Target: manager, CallData: data})
	}

	results, err := multicall.Aggregate3Chunked(ctx, c.caller, c.multicall, calls, 0)
	if err != nil {
		return nil, err
	}

	out := make([][]any, 0, len(results))
	for _, result := range results {
		values, err := positionManagerABI.Unpack(method, result.ReturnData)
		if err != nil {
			return nil, fmt.Errorf("failed to decode %s: %w", method, err)
		}

		out = append(out, values)
	}

	return out, nil
}

// SqrtPriceAt returns the price of a pool at a block, nil being the latest one.
func (c *Client) SqrtPriceAt(ctx context.Context, pool common.Address, blockNumber *big.Int) (*big.Int, error) {
	values, err := callAt(ctx, c.caller, poolABI, pool, blockNumber, "slot0")
	if err != nil {
		return nil, err
	}

	return asBig(values, 0)
}

// MintRequest describes a new liquidity position.
type MintRequest struct {
	Pool common.Address

	TickLower int32
	TickUpper int32

	// Amount0 and Amount1 are the most to deposit, in raw base units. The pool
	// takes them in the ratio its price dictates, so one of them is usually not
	// used up.
	Amount0 *big.Int
	Amount1 *big.Int

	// SlippageBps is how far the price may move before the mint is mined.
	SlippageBps int
}

// MintPlan is what a mint would do at the current price.
type MintPlan struct {
	Request MintRequest
	Pool    *Pool

	Liquidity *big.Int

	// Amount0 and Amount1 are the deposit at the current price, and the Min
	// values the smallest one accepted.
	Amount0    *big.Int
	Amount1    *big.Int
	Amount0Min *big.Int
	Amount1Min *big.Int
}

// MintResult is the outcome of a mint, decoded from its events.
type MintResult struct {
	Plan *MintPlan

	TokenID   *big.Int
	Liquidity *big.Int
	Amount0   *big.Int
	Amount1   *big.Int

	Tx *evm.TxResult
}

// PlanMint works out the deposit of a mint without sending anything.
func (c *Client) PlanMint(ctx context.Context, req MintRequest) (*MintPlan, error) {
	if err := validateSlippage(req.SlippageBps); err != nil {
		return nil, err
	}

	if req.Amount0 == nil || req.Amount1 == nil || req.Amount0.Sign() < 0 || req.Amount1.Sign() < 0 {
		return nil, fmt.Errorf("both deposit amounts are required and must not be negative")
	}

	lower, upper, err := sqrtRange(req.TickLower, req.TickUpper)
	if err != nil {
		return nil, err
	}

	pool, err := c.Pool(ctx, req.Pool)
	if err != nil {
		return nil, err
	}

	if req.TickLower%pool.TickSpacing != 0 || req.TickUpper%pool.TickSpacing != 0 {
		return nil, fmt.Errorf("the ticks [%d, %d] are not multiples of the tick spacing %d",
			req.TickLower, req.TickUpper, pool.TickSpacing)
	}

	depositAt := func(sqrtPrice *big.Int) (liquidity, amount0, amount1 *big.Int) {
		liquidity = LiquidityForAmounts(sqrtPrice, lower, upper, req.Amount0, req.Amount1)
		amount0, amount1 = AmountsForLiquidity(sqrtPrice, lower, upper, liquidity)

		return liquidity, amount0, amount1
	}

	plan := &MintPlan{Request: req, Pool: pool}
	plan.Liquidity, plan.Amount0, plan.Amount1 = depositAt(pool.SqrtPriceX96)

	if plan.Liquidity.Sign() == 0 {
		return nil, fmt.Errorf("%w: the deposit is too small, or holds only the token this range does not take",
			ErrNoLiquidity)
	}

	plan.Amount0Min, plan.Amount1Min, err = minimumAmounts(pool.SqrtPriceX96, req.SlippageBps,
		func(sqrtPrice *big.Int) (*big.Int, *big.Int) {
			_, amount0, amount1 := depositAt(sqrtPrice)
			return amount0, amount1
		})

	return plan, err
}

// Mint opens a position: it approves the position manager for both tokens,
// sends the mint and reads the token id back from the events.
func (c *Client) Mint(ctx context.Context, req MintRequest) (*MintResult, error) {
	sender, err := c.requireSender()
	if err != nil {
		return nil, err
	}

	manager, err := c.requirePositionManager()
	if err != nil {
		return nil, err
	}

	plan, err := c.PlanMint(ctx, req)
	if err != nil {
		return nil, err
	}

	for asset, amount := range map[common.Address]*big.Int{
		plan.Pool.Token0: req.Amount0,
		plan.Pool.Token1: req.Amount1,
	} {
		if amount.Sign() == 0 {
			continue
		}

		if err := c.ensureAllowance(ctx, asset, manager, amount); err != nil {
			return nil, err
		}
	}

	// the approvals took time, so the bounds have to follow the price now
	if plan, err = c.PlanMint(ctx, req); err != nil {
		return nil, err
	}

	data, err := positionManagerABI.Pack("mint", mintParams{
		Token0:         plan.Pool.Token0,
		Token1:         plan.Pool.Token1,
		Fee:            new(big.Int).SetUint64(uint64(plan.Pool.Fee)),
		TickLower:      big.NewInt(int64(req.TickLower)),
		TickUpper:      big.NewInt(int64(req.TickUpper)),
		Amount0Desired: req.Amount0,
		Amount1Desired: req.Amount1,
		Amount0Min:     plan.Amount0Min,
		Amount1Min:     plan.Amount1Min,
		Recipient:      sender.Address(),
		Deadline:       newDeadline(),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to encode mint: %w", err)
	}

	txResult, err := sender.SendAndWait(ctx, evm.SendRequest{To: &manager, Data: data, Label: "uniswap v3 mint"})
	result := &MintResult{Plan: plan, Tx: txResult}

	if err != nil {
		return result, err
	}

	for _, entry := range txResult.Receipt.Logs {
		change, ok, err := DecodeLiquidityChange(entry, manager)
		if err != nil {
			return result, err
		}

		if ok && change.Delta.Sign() > 0 {
			result.TokenID = change.TokenID
			result.Liquidity = change.Delta
			result.Amount0 = change.Amount0
			result.Amount1 = change.Amount1

			log.Infof("uniswap v3: minted position #%s, liquidity %s", result.TokenID, result.Liquidity)

			return result, nil
		}
	}

	return result, fmt.Errorf("the mint %s succeeded but its IncreaseLiquidity event was not found", txResult.Hash.Hex())
}

// WithdrawResult is the outcome of a withdrawal, decoded from its events.
type WithdrawResult struct {
	// Principal0 and Principal1 are the withdrawn liquidity.
	Principal0 *big.Int
	Principal1 *big.Int

	// Fee0 and Fee1 are what was collected on top of it.
	Fee0 *big.Int
	Fee1 *big.Int

	Tx *evm.TxResult
}

// Withdraw removes all the liquidity of a position and collects it together
// with the fees, in one transaction. The empty NFT is kept.
func (c *Client) Withdraw(ctx context.Context, tokenID *big.Int, slippageBps int) (*WithdrawResult, error) {
	sender, err := c.requireSender()
	if err != nil {
		return nil, err
	}

	manager, err := c.requirePositionManager()
	if err != nil {
		return nil, err
	}

	if err := validateSlippage(slippageBps); err != nil {
		return nil, err
	}

	position, err := c.Position(ctx, tokenID, nil)
	if err != nil {
		return nil, err
	}

	var steps [][]byte

	if position.Liquidity.Sign() > 0 {
		data, err := c.packDecreaseAll(ctx, position, slippageBps)
		if err != nil {
			return nil, err
		}

		steps = append(steps, data)
	}

	collect, err := positionManagerABI.Pack("collect", collectParams{
		TokenID:    tokenID,
		Recipient:  sender.Address(),
		Amount0Max: maxUint128,
		Amount1Max: maxUint128,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to encode collect: %w", err)
	}

	data, err := positionManagerABI.Pack("multicall", append(steps, collect))
	if err != nil {
		return nil, fmt.Errorf("failed to encode multicall: %w", err)
	}

	txResult, err := sender.SendAndWait(ctx, evm.SendRequest{To: &manager, Data: data, Label: "uniswap v3 withdraw"})
	if err != nil {
		return &WithdrawResult{Tx: txResult}, err
	}

	return decodeWithdraw(txResult, manager)
}

func (c *Client) packDecreaseAll(ctx context.Context, position *Position, slippageBps int) ([]byte, error) {
	lower, upper, err := position.SqrtRange()
	if err != nil {
		return nil, err
	}

	pool, err := c.PoolAddress(ctx, position.Token0, position.Token1, position.Fee)
	if err != nil {
		return nil, err
	}

	sqrtPrice, err := c.SqrtPriceAt(ctx, pool, nil)
	if err != nil {
		return nil, err
	}

	min0, min1, err := minimumAmounts(sqrtPrice, slippageBps, func(sqrtPrice *big.Int) (*big.Int, *big.Int) {
		return AmountsForLiquidity(sqrtPrice, lower, upper, position.Liquidity)
	})
	if err != nil {
		return nil, err
	}

	data, err := positionManagerABI.Pack("decreaseLiquidity", decreaseLiquidityParams{
		TokenID:    position.TokenID,
		Liquidity:  position.Liquidity,
		Amount0Min: min0,
		Amount1Min: min1,
		Deadline:   newDeadline(),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to encode decreaseLiquidity: %w", err)
	}

	return data, nil
}

func decodeWithdraw(txResult *evm.TxResult, manager common.Address) (*WithdrawResult, error) {
	result := &WithdrawResult{
		Principal0: new(big.Int), Principal1: new(big.Int),
		Fee0: new(big.Int), Fee1: new(big.Int),
		Tx: txResult,
	}

	collectEvent := positionManagerABI.Events["Collect"]

	for _, entry := range txResult.Receipt.Logs {
		change, ok, err := DecodeLiquidityChange(entry, manager)
		if err != nil {
			return result, err
		}

		if ok && change.Delta.Sign() < 0 {
			result.Principal0, result.Principal1 = change.Amount0, change.Amount1
			continue
		}

		// the pool emits a Collect of its own, with another topic
		if entry.Address != manager || len(entry.Topics) == 0 || entry.Topics[0] != collectEvent.ID {
			continue
		}

		values, err := collectEvent.Inputs.NonIndexed().Unpack(entry.Data)
		if err != nil {
			return result, fmt.Errorf("failed to decode the Collect event: %w", err)
		}

		collected0, err := asBig(values, 1)
		if err != nil {
			return result, err
		}

		collected1, err := asBig(values, 2)
		if err != nil {
			return result, err
		}

		// decreaseLiquidity comes before collect, so the principal is known
		result.Fee0 = new(big.Int).Sub(collected0, result.Principal0)
		result.Fee1 = new(big.Int).Sub(collected1, result.Principal1)
	}

	return result, nil
}

// UncollectedFees returns the fees a position has earned and not collected yet,
// by simulating a collect as its owner.
func (c *Client) UncollectedFees(
	ctx context.Context, tokenID *big.Int, owner common.Address,
) (amount0, amount1 *big.Int, err error) {
	manager, err := c.requirePositionManager()
	if err != nil {
		return nil, nil, err
	}

	data, err := positionManagerABI.Pack("collect", collectParams{
		TokenID: tokenID, Recipient: owner, Amount0Max: maxUint128, Amount1Max: maxUint128,
	})
	if err != nil {
		return nil, nil, err
	}

	output, err := c.caller.CallContract(ctx, ethereum.CallMsg{From: owner, To: &manager, Data: data}, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to simulate the collect of position #%s: %w", tokenID, err)
	}

	values, err := positionManagerABI.Unpack("collect", output)
	if err != nil {
		return nil, nil, err
	}

	if amount0, err = asBig(values, 0); err != nil {
		return nil, nil, err
	}

	amount1, err = asBig(values, 1)

	return amount0, amount1, err
}

// LiquidityChange is a decoded IncreaseLiquidity or DecreaseLiquidity event.
type LiquidityChange struct {
	TokenID *big.Int

	// Delta is the signed change of the position's liquidity.
	Delta *big.Int

	Amount0 *big.Int
	Amount1 *big.Int
}

// LiquidityTopics returns the topics of the position manager's liquidity
// events, for a log filter.
func LiquidityTopics() []common.Hash {
	return []common.Hash{
		positionManagerABI.Events["IncreaseLiquidity"].ID,
		positionManagerABI.Events["DecreaseLiquidity"].ID,
	}
}

// DecodeLiquidityChange decodes a liquidity event of the position manager. ok
// is false for any other log.
func DecodeLiquidityChange(entry *ethtypes.Log, manager common.Address) (change *LiquidityChange, ok bool, err error) {
	if entry.Address != manager || len(entry.Topics) != 2 {
		return nil, false, nil
	}

	event := positionManagerABI.Events["IncreaseLiquidity"]
	decrease := entry.Topics[0] == positionManagerABI.Events["DecreaseLiquidity"].ID

	if !decrease && entry.Topics[0] != event.ID {
		return nil, false, nil
	}

	// both events have the same fields
	values, err := event.Inputs.NonIndexed().Unpack(entry.Data)
	if err != nil {
		return nil, false, fmt.Errorf("failed to decode the liquidity event: %w", err)
	}

	change = &LiquidityChange{TokenID: entry.Topics[1].Big()}

	for i, field := range []**big.Int{&change.Delta, &change.Amount0, &change.Amount1} {
		if *field, err = asBig(values, i); err != nil {
			return nil, false, err
		}
	}

	if decrease {
		change.Delta = new(big.Int).Neg(change.Delta)
	}

	return change, true, nil
}

func validateSlippage(slippageBps int) error {
	if slippageBps <= 0 || slippageBps >= 10000 {
		return fmt.Errorf("slippageBps must be between 1 and 9999")
	}

	return nil
}

// minimumAmounts returns the smallest token amounts over a price move of
// slippageBps in either direction.
//
// Taking a percentage off the current amounts, as a swap does, is wrong here:
// in a narrow range the split between the tokens moves much faster than the
// price, so such a bound rejects harmless moves.
func minimumAmounts(
	sqrtPrice *big.Int, slippageBps int, amountsAt func(sqrtPrice *big.Int) (*big.Int, *big.Int),
) (min0, min1 *big.Int, err error) {
	move := float64(slippageBps) / 10000

	low0, low1 := amountsAt(scaleBig(sqrtPrice, math.Sqrt(1-move)))
	high0, high1 := amountsAt(scaleBig(sqrtPrice, math.Sqrt(1+move)))

	min0, min1 = minBig(low0, high0), minBig(low1, high1)

	// zero on both sides would accept any price
	if min0.Sign() == 0 && min1.Sign() == 0 {
		return nil, nil, fmt.Errorf(
			"a slippage of %d bps spans the whole price range, which leaves no protection: lower it or widen the range",
			slippageBps)
	}

	return min0, min1, nil
}

func scaleBig(value *big.Int, factor float64) *big.Int {
	out, _ := new(big.Float).Mul(new(big.Float).SetInt(value), big.NewFloat(factor)).Int(nil)
	return out
}

func newDeadline() *big.Int {
	return big.NewInt(time.Now().Add(positionDeadline).Unix())
}
