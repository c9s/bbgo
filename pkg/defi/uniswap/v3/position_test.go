package v3

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/chain/evm"
	"github.com/c9s/bbgo/pkg/chain/evm/multicall"
)

var testManager = common.HexToAddress("0x0000000000000000000000000000000000000f04")

// fakeManager adds a position manager to the fake deployment.
type fakeManager struct {
	*fakeDex

	positions map[uint64]*Position
	ids       []uint64
}

func (f *fakeManager) CallContract(ctx context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
	if *msg.To == testManager {
		return f.dispatchManager(msg.Data)
	}

	// a batch goes to a single contract in this package
	if *msg.To == testMulticall {
		method := multicall.ABI().Methods["aggregate3"]

		args, err := method.Inputs.Unpack(msg.Data[4:])
		if err != nil {
			return nil, err
		}

		calls := *abi.ConvertType(args[0], new([]multicall.Call)).(*[]multicall.Call)
		if calls[0].Target == testManager {
			results := make([]multicall.Result, 0, len(calls))
			for _, c := range calls {
				data, err := f.dispatchManager(c.CallData)
				if err != nil {
					return nil, err
				}

				results = append(results, multicall.Result{Success: true, ReturnData: data})
			}

			return method.Outputs.Pack(results)
		}
	}

	return f.fakeDex.CallContract(ctx, msg, block)
}

func (f *fakeManager) dispatchManager(data []byte) ([]byte, error) {
	method, err := positionManagerABI.MethodById(data)
	if err != nil {
		return nil, err
	}

	args, err := method.Inputs.Unpack(data[4:])
	if err != nil {
		return nil, err
	}

	switch method.Name {
	case "balanceOf":
		return method.Outputs.Pack(big.NewInt(int64(len(f.ids))))
	case "tokenOfOwnerByIndex":
		return method.Outputs.Pack(new(big.Int).SetUint64(f.ids[args[1].(*big.Int).Uint64()]))
	case "positions":
		p, ok := f.positions[args[0].(*big.Int).Uint64()]
		if !ok {
			return nil, errors.New("execution reverted: Invalid token ID")
		}

		zero := new(big.Int)

		return method.Outputs.Pack(zero, common.Address{}, p.Token0, p.Token1, big.NewInt(int64(p.Fee)),
			big.NewInt(int64(p.TickLower)), big.NewInt(int64(p.TickUpper)), p.Liquidity, zero, zero, zero, zero)
	}

	return nil, errors.New("execution reverted: unknown manager method")
}

func newManagerClient(t *testing.T, sender TxSender) (*Client, *fakeManager) {
	t.Helper()

	fake := &fakeManager{
		fakeDex: newFakeDex(),
		ids:     []uint64{7, 9},
		positions: map[uint64]*Position{
			7: {Token0: testUSDC, Token1: testWETH, Fee: FeeTier500, TickLower: -600, TickUpper: 600, Liquidity: big.NewInt(1e12)},
			9: {Token0: testUSDC, Token1: testWETH, Fee: FeeTier3000, TickLower: -60, TickUpper: 60, Liquidity: new(big.Int)},
		},
	}

	deployment := testDeployment
	deployment.PositionManager = testManager

	chain, _ := evm.LookupChain("ethereum")
	client, err := NewClient(context.Background(), chain, fake, Options{Override: &deployment, Sender: sender})
	require.NoError(t, err)

	return client, fake
}

func managerLog(t *testing.T, name string, tokenID int64, values ...any) *ethtypes.Log {
	t.Helper()

	event := positionManagerABI.Events[name]
	data, err := event.Inputs.NonIndexed().Pack(values...)
	require.NoError(t, err)

	return &ethtypes.Log{
		Address: testManager, Topics: []common.Hash{event.ID, common.BigToHash(big.NewInt(tokenID))}, Data: data,
	}
}

func unpackManagerCall(t *testing.T, data []byte, name string, out any) any {
	t.Helper()

	method, err := positionManagerABI.MethodById(data)
	require.NoError(t, err)
	require.Equal(t, name, method.Name)

	args, err := method.Inputs.Unpack(data[4:])
	require.NoError(t, err)

	return abi.ConvertType(args[0], out)
}

func TestPositionsOf(t *testing.T) {
	client, _ := newManagerClient(t, nil)

	positions, err := client.PositionsOf(context.Background(), testUser)
	require.NoError(t, err)
	require.Len(t, positions, 2)

	assert.Equal(t, int64(7), positions[0].TokenID.Int64())
	assert.Equal(t, testUSDC, positions[0].Token0)
	assert.Equal(t, FeeTier500, positions[0].Fee)
	assert.Equal(t, int32(-600), positions[0].TickLower, "a negative tick has to survive the int24 decoding")
	assert.Equal(t, int32(600), positions[0].TickUpper)
	assert.Equal(t, int64(1e12), positions[0].Liquidity.Int64())
	assert.Zero(t, positions[1].Liquidity.Sign())
}

func TestMint(t *testing.T) {
	sender := &fakeSender{address: testUser, receipt: &ethtypes.Receipt{Status: 1, Logs: []*ethtypes.Log{
		managerLog(t, "IncreaseLiquidity", 42, big.NewInt(999), big.NewInt(11), big.NewInt(22)),
	}}}
	client, _ := newManagerClient(t, sender)

	req := MintRequest{
		Pool: testPool500, TickLower: -600, TickUpper: 600,
		Amount0: big.NewInt(1e9), Amount1: big.NewInt(1e9), SlippageBps: 50,
	}

	result, err := client.Mint(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, int64(42), result.TokenID.Int64())
	assert.Equal(t, int64(999), result.Liquidity.Int64())
	assert.Equal(t, int64(22), result.Amount1.Int64())

	// both tokens are approved for the manager, not for the router
	require.Len(t, sender.requests, 3)
	for _, approval := range sender.requests[:2] {
		assert.Contains(t, common.Bytes2Hex(approval.Data), common.Bytes2Hex(testManager.Bytes()))
	}

	mint := sender.requests[2]
	assert.Equal(t, testManager, *mint.To)

	params := unpackManagerCall(t, mint.Data, "mint", new(mintParams)).(*mintParams)
	assert.Equal(t, int64(-600), params.TickLower.Int64())
	assert.Equal(t, testUser, params.Recipient)
	assert.Equal(t, req.Amount0, params.Amount0Desired)
	assert.Positive(t, params.Deadline.Sign())

	// the floor allows the ratio to shift, so it is well below 50 bps off
	for _, floor := range []*big.Int{params.Amount0Min, params.Amount1Min} {
		assert.Positive(t, floor.Sign())
		assert.Negative(t, floor.Cmp(big.NewInt(995_000_000)))
	}
}

func TestPlanMintRejects(t *testing.T) {
	client, _ := newManagerClient(t, nil)
	valid := MintRequest{
		Pool: testPool500, TickLower: -600, TickUpper: 600,
		Amount0: big.NewInt(1e9), Amount1: big.NewInt(1e9), SlippageBps: 50,
	}

	for name, c := range map[string]struct {
		change func(r *MintRequest)
		want   string
	}{
		"no slippage":        {func(r *MintRequest) { r.SlippageBps = 0 }, "slippageBps"},
		"a missing amount":   {func(r *MintRequest) { r.Amount1 = nil }, "both deposit amounts"},
		"unaligned ticks":    {func(r *MintRequest) { r.TickLower = -601 }, "multiples of the tick spacing"},
		"an inverted range":  {func(r *MintRequest) { r.TickLower = 660 }, "invalid tick range"},
		"the wrong token":    {func(r *MintRequest) { r.Amount1 = new(big.Int) }, "no liquidity"},
		"an unbounded price": {func(r *MintRequest) { r.TickLower, r.TickUpper, r.SlippageBps = -60, 60, 500 }, "no protection"},
	} {
		t.Run(name, func(t *testing.T) {
			req := valid
			c.change(&req)

			_, err := client.PlanMint(context.Background(), req)
			assert.ErrorContains(t, err, c.want)
		})
	}

	_, err := client.Mint(context.Background(), valid)
	assert.ErrorIs(t, err, ErrReadOnly)
}

func TestWithdraw(t *testing.T) {
	sender := &fakeSender{address: testUser, receipt: &ethtypes.Receipt{Status: 1, Logs: []*ethtypes.Log{
		managerLog(t, "DecreaseLiquidity", 7, big.NewInt(1e12), big.NewInt(100), big.NewInt(200)),
		managerLog(t, "Collect", 7, testUser, big.NewInt(103), big.NewInt(204)),
	}}}
	client, _ := newManagerClient(t, sender)

	result, err := client.Withdraw(context.Background(), big.NewInt(7), 50)
	require.NoError(t, err)
	assert.Equal(t, int64(100), result.Principal0.Int64())
	assert.Equal(t, int64(3), result.Fee0.Int64())
	assert.Equal(t, int64(4), result.Fee1.Int64())

	steps := *unpackManagerCall(t, sender.requests[0].Data, "multicall", new([][]byte)).(*[][]byte)
	require.Len(t, steps, 2)

	decrease := unpackManagerCall(t, steps[0], "decreaseLiquidity", new(decreaseLiquidityParams)).(*decreaseLiquidityParams)
	assert.Equal(t, int64(1e12), decrease.Liquidity.Int64())
	assert.Positive(t, decrease.Amount0Min.Sign())

	collect := unpackManagerCall(t, steps[1], "collect", new(collectParams)).(*collectParams)
	assert.Equal(t, testUser, collect.Recipient)

	// an empty position has only fees to collect
	_, err = client.Withdraw(context.Background(), big.NewInt(9), 50)
	require.NoError(t, err)
	assert.Len(t, *unpackManagerCall(t, sender.requests[1].Data, "multicall", new([][]byte)).(*[][]byte), 1)
}

func TestDecodeLiquidityChange(t *testing.T) {
	entry := managerLog(t, "DecreaseLiquidity", 7, big.NewInt(5), big.NewInt(1), big.NewInt(2))

	change, ok, err := DecodeLiquidityChange(entry, testManager)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(-5), change.Delta.Int64())

	// another contract, and another event of the same one
	_, ok, err = DecodeLiquidityChange(entry, testRouter)
	require.NoError(t, err)
	assert.False(t, ok)

	_, ok, err = DecodeLiquidityChange(
		managerLog(t, "Collect", 7, testUser, big.NewInt(1), big.NewInt(1)), testManager)
	require.NoError(t, err)
	assert.False(t, ok)
}
