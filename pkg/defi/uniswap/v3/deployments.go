package v3

import (
	"fmt"
	"strings"

	"github.com/ethereum/go-ethereum/common"

	"github.com/c9s/bbgo/pkg/chain/evm"
)

// Fee tiers, in hundredths of a basis point: 3000 is 0.3%.
//
// Uniswap and PancakeSwap do not use the same ladder: Pancake replaced the
// 0.3% tier with 0.25%, so a hardcoded 3000 finds no pool on Pancake.
const (
	FeeTier100   uint32 = 100   // 0.01%
	FeeTier500   uint32 = 500   // 0.05%
	FeeTier2500  uint32 = 2500  // 0.25%, PancakeSwap only
	FeeTier3000  uint32 = 3000  // 0.3%, Uniswap only
	FeeTier10000 uint32 = 10000 // 1%
)

const (
	uniswapName     = "uniswap"
	pancakeswapName = "pancakeswap"
)

// Deployment is one v3-style factory and its companion contracts on one chain.
type Deployment struct {
	// Name identifies the deployment in configuration, for example "uniswap".
	Name string

	ChainID evm.ChainID

	Factory  common.Address
	QuoterV2 common.Address

	// SwapRouter must be a SwapRouter02-style router, whose exactInputSingle
	// has no deadline field. PancakeSwap publishes both kinds: its "SwapRouter"
	// is the older one and reverts on this package's calls, its "SmartRouter"
	// is the one to use.
	SwapRouter common.Address

	// PositionManager is the NonfungiblePositionManager holding the liquidity
	// positions.
	PositionManager common.Address

	// FeeTiers is the ladder to probe when searching for a pool.
	FeeTiers []uint32
}

func (d Deployment) String() string {
	return fmt.Sprintf("%s v3 on %s: factory=%s quoter=%s router=%s",
		d.Name, d.ChainID, d.Factory.Hex(), d.QuoterV2.Hex(), d.SwapRouter.Hex())
}

// deployment addresses. Every address is stored in EIP-55 checksum form, which
// TestDeploymentChecksum enforces, and the live integration test verifies that
// each factory, quoter and router actually answers on its chain.
//
// The first deployment of a chain is its default.
var deployments = map[evm.ChainID][]Deployment{
	evm.ChainIDEthereum: {
		{
			Name:            uniswapName,
			Factory:         common.HexToAddress("0x1F98431c8aD98523631AE4a59f267346ea31F984"),
			QuoterV2:        common.HexToAddress("0x61fFE014bA17989E743c5F6cB21bF9697530B21e"),
			SwapRouter:      common.HexToAddress("0x68b3465833fb72A70ecDF485E0e4C7bD8665Fc45"),
			PositionManager: common.HexToAddress("0xC36442b4a4522E871399CD717aBDD847Ab11FE88"),
			FeeTiers:        []uint32{FeeTier100, FeeTier500, FeeTier3000, FeeTier10000},
		},
	},

	evm.ChainIDPolygon: {
		{
			Name:            uniswapName,
			Factory:         common.HexToAddress("0x1F98431c8aD98523631AE4a59f267346ea31F984"),
			QuoterV2:        common.HexToAddress("0x61fFE014bA17989E743c5F6cB21bF9697530B21e"),
			SwapRouter:      common.HexToAddress("0x68b3465833fb72A70ecDF485E0e4C7bD8665Fc45"),
			PositionManager: common.HexToAddress("0xC36442b4a4522E871399CD717aBDD847Ab11FE88"),
			FeeTiers:        []uint32{FeeTier100, FeeTier500, FeeTier3000, FeeTier10000},
		},
	},

	// Uniswap v3 is deployed on BSC, but PancakeSwap v3 holds most of the
	// liquidity there, so both are available and Pancake is the default.
	evm.ChainIDBSC: {
		{
			Name:            pancakeswapName,
			Factory:         common.HexToAddress("0x0BFbCF9fa4f9C56B0F40a671Ad40E0805A091865"),
			QuoterV2:        common.HexToAddress("0xB048Bbc1Ee6b733FFfCFb9e9CeF7375518e25997"),
			SwapRouter:      common.HexToAddress("0x13f4EA83D0bd40E75C8222255bc855a974568Dd4"),
			PositionManager: common.HexToAddress("0x46A15B0b27311cedF172AB29E4f4766fbE7F4364"),
			FeeTiers:        []uint32{FeeTier100, FeeTier500, FeeTier2500, FeeTier10000},
		},
		{
			Name:            uniswapName,
			Factory:         common.HexToAddress("0xdB1d10011AD0Ff90774D0C6Bb92e5C5c8b4461F7"),
			QuoterV2:        common.HexToAddress("0x78D78E420Da98ad378D7799bE8f4AF69033EB077"),
			SwapRouter:      common.HexToAddress("0xB971eF87ede563556b2ED4b1C0b0019111Dd85d2"),
			PositionManager: common.HexToAddress("0x7b8A01B39D58278b5DE7e48c8449c9f4F5170613"),
			FeeTiers:        []uint32{FeeTier100, FeeTier500, FeeTier3000, FeeTier10000},
		},
	},

	evm.ChainIDBSCTestnet: {
		{
			Name:            pancakeswapName,
			Factory:         common.HexToAddress("0x0BFbCF9fa4f9C56B0F40a671Ad40E0805A091865"),
			QuoterV2:        common.HexToAddress("0xbC203d7f83677c7ed3F7acEc959963E7F4ECC5C2"),
			SwapRouter:      common.HexToAddress("0x9a489505a00cE272eAa5e07Dba6491314CaE3796"),
			PositionManager: common.HexToAddress("0x427bF5b37357632377eCbEC9de3626C71A5396c1"),
			FeeTiers:        []uint32{FeeTier100, FeeTier500, FeeTier2500, FeeTier10000},
		},
	},
}

// LookupDeployment returns a deployment by chain and name. An empty name
// returns the chain's default.
func LookupDeployment(chainID evm.ChainID, name string) (Deployment, error) {
	list, ok := deployments[chainID]
	if !ok || len(list) == 0 {
		return Deployment{}, fmt.Errorf("no uniswap v3 style deployment is configured for chain %s", chainID)
	}

	if name == "" {
		d := list[0]
		d.ChainID = chainID

		return d, nil
	}

	wanted := strings.ToLower(strings.TrimSpace(name))
	for _, d := range list {
		if d.Name == wanted {
			d.ChainID = chainID
			return d, nil
		}
	}

	available := make([]string, 0, len(list))
	for _, d := range list {
		available = append(available, d.Name)
	}

	return Deployment{}, fmt.Errorf("unknown deployment %q on chain %s, available: %s",
		name, chainID, strings.Join(available, ", "))
}

// Deployments lists the configured deployments of a chain, the default first.
func Deployments(chainID evm.ChainID) []Deployment {
	list := deployments[chainID]

	out := make([]Deployment, 0, len(list))
	for _, d := range list {
		d.ChainID = chainID
		out = append(out, d)
	}

	return out
}
