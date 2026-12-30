package max

import (
	"fmt"
	"strings"

	v3 "github.com/c9s/bbgo/pkg/exchange/max/maxapi/v3"
)

// networkAliases maps the network names used by other exchanges to the chain
// name in the MAX network protocols, e.g. "tron" in "tron-trc20".
var networkAliases = map[string]string{
	"btc":   "bitcoin",
	"eth":   "ethereum",
	"erc20": "ethereum",
	"trx":   "tron",
	"trc20": "tron",
	"bep20": "bsc",
	"matic": "polygon",
	"sol":   "solana",
	"avaxc": "avalanche c",
	"ltc":   "litecoin",
	"bch":   "bitcoincash",
	"xrp":   "ripple",
	"doge":  "dogecoin",
	"dot":   "polkadot",
	"ada":   "cardano",
	"xtz":   "tezos",
	"etc":   "ethereumclassic",
	"xlm":   "stellar",
	"tao":   "bittensor",
	"apt":   "aptos",
	"hbar":  "hedera",
}

// chainName returns the chain of a network name or of a MAX network protocol,
// which is the chain optionally followed by the token standard.
func chainName(network string) string {
	chain, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(network)), "-")
	if name, ok := networkAliases[chain]; ok {
		return name
	}

	return chain
}

// selectWithdrawalAddress finds the whitelisted address to withdraw to.
//
// The same address can be whitelisted on several chains (EVM chains share the
// address format), and the entry decides the chain of the withdrawal. So the
// network must match when it is given, and must be given when it is ambiguous.
func selectWithdrawalAddress(addresses []v3.WithdrawalAddress, address, network string) (*v3.WithdrawalAddress, error) {
	var matched *v3.WithdrawalAddress
	var found bool
	var protocols []string

	for i := range addresses {
		a := &addresses[i]
		if a.Address != address {
			continue
		}

		// an internal transfer does not go through any chain, its network protocol is empty
		if a.IsInternal {
			return a, nil
		}

		found = true
		protocols = append(protocols, a.NetworkProtocol)
		if network != "" && chainName(a.NetworkProtocol) != chainName(network) {
			continue
		}

		if matched == nil {
			matched = a
		} else if chainName(matched.NetworkProtocol) != chainName(a.NetworkProtocol) {
			return nil, fmt.Errorf("address %s is in the whitelist of more than one network, the network is required", address)
		}
	}

	if !found {
		return nil, fmt.Errorf("address %s is not in the whitelist", address)
	}

	if matched == nil {
		return nil, fmt.Errorf("address %s is not in the whitelist of network %s, only in: %s", address, network, strings.Join(protocols, ", "))
	}

	return matched, nil
}
