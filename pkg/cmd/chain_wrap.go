package cmd

import (
	"context"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/spf13/cobra"

	"github.com/c9s/bbgo/pkg/chain/evm"
	"github.com/c9s/bbgo/pkg/chain/evm/token"
)

func init() {
	for _, cmd := range []*cobra.Command{chainWrapCmd, chainUnwrapCmd} {
		cmd.Flags().String("amount", "", "the amount, as a decimal number")
		cmd.Flags().Bool("confirm", false, "actually broadcast the transaction instead of only simulating it")
		chainCmd.AddCommand(cmd)
	}
}

// go run ./cmd/bbgo chain wrap --session=bsc --amount=0.1 [--confirm]
var chainWrapCmd = &cobra.Command{
	Use:          "wrap",
	Short:        "Wrap the native currency, for example BNB to WBNB (simulates unless --confirm is given)",
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runWrap(cmd, "WRAP", func(contract common.Address, amount *big.Int) (evm.SendRequest, error) {
			data, err := token.WrapCallData()
			return evm.SendRequest{To: &contract, Value: amount, Data: data, Label: "wrap"}, err
		})
	},
}

// go run ./cmd/bbgo chain unwrap --session=bsc --amount=0.1 [--confirm]
var chainUnwrapCmd = &cobra.Command{
	Use:          "unwrap",
	Short:        "Unwrap the wrapped native token, for example WBNB to BNB (simulates unless --confirm is given)",
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runWrap(cmd, "UNWRAP", func(contract common.Address, amount *big.Int) (evm.SendRequest, error) {
			data, err := token.UnwrapCallData(amount)
			return evm.SendRequest{To: &contract, Data: data, Label: "unwrap"}, err
		})
	},
}

func runWrap(
	cmd *cobra.Command, title string, build func(contract common.Address, amount *big.Int) (evm.SendRequest, error),
) error {
	ctx := context.Background()

	environ, session, err := selectChainSession(ctx, cmd)
	if err != nil {
		return err
	}

	defer environ.CloseChainSessions()

	sender, err := requireSender(session)
	if err != nil {
		return err
	}

	amountFlag, err := cmd.Flags().GetString("amount")
	if err != nil {
		return err
	}

	confirm, err := cmd.Flags().GetBool("confirm")
	if err != nil {
		return err
	}

	chain := session.EVMChain()

	wrapped, err := session.TokenRegistry().Resolve(ctx, chain.WrappedNative)
	if err != nil {
		return err
	}

	amount, err := token.ParseAmount(amountFlag, chain.NativeDecimals)
	if err != nil {
		return err
	}

	if amount.Sign() <= 0 {
		return fmt.Errorf("--amount must be positive")
	}

	req, err := build(wrapped.Address, amount)
	if err != nil {
		return err
	}

	fmt.Printf("%s %s %s / %s on %s\n",
		title, token.FormatRaw(amount, chain.NativeDecimals), chain.NativeSymbol, wrapped.Symbol, chain.Name)

	if err := printPlan(ctx, session, sender, req); err != nil {
		return err
	}

	if !confirm {
		fmt.Printf("\ndry run only, nothing was sent. pass --confirm to broadcast.\n")
		return nil
	}

	result, err := sender.SendAndWait(ctx, req)
	if result != nil {
		printResult(session, result)
	}

	return err
}
