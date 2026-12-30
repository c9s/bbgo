package cmd

import (
	"context"
	"fmt"
	"math/big"

	"github.com/spf13/cobra"

	"github.com/c9s/bbgo/pkg/chain/evm/token"
	v3 "github.com/c9s/bbgo/pkg/defi/uniswap/v3"
)

func init() {
	uniswapPositionsCmd.Flags().Bool("all", false, "also list the positions with no liquidity left")

	uniswapMintCmd.Flags().String("base", "", "the base token symbol or address")
	uniswapMintCmd.Flags().String("quote", "", "the quote token symbol or address")
	uniswapMintCmd.Flags().Uint32("fee", 0, "the fee tier of the pool, for example 500")
	uniswapMintCmd.Flags().String("base-amount", "0", "the most to deposit of the base token")
	uniswapMintCmd.Flags().String("quote-amount", "0", "the most to deposit of the quote token")
	uniswapMintCmd.Flags().Float64("lower", 0, "the lower price of the range, in quote per base")
	uniswapMintCmd.Flags().Float64("upper", 0, "the upper price of the range, in quote per base")
	uniswapMintCmd.Flags().Int("slippage", 50, "how far the price may move before the mint, in basis points")
	uniswapMintCmd.Flags().Bool("confirm", false, "actually send the mint")

	uniswapWithdrawCmd.Flags().String("id", "", "the token id of the position")
	uniswapWithdrawCmd.Flags().Int("slippage", 50, "how far the price may move before the withdrawal, in basis points")
	uniswapWithdrawCmd.Flags().Bool("confirm", false, "actually send the withdrawal")

	uniswapCmd.AddCommand(uniswapPositionsCmd)
	uniswapCmd.AddCommand(uniswapMintCmd)
	uniswapCmd.AddCommand(uniswapWithdrawCmd)
}

// printPosition prints one position with what it holds now.
func printPosition(ctx context.Context, client *v3.Client, position *v3.Position) error {
	token0, err := client.Token(ctx, position.Token0)
	if err != nil {
		return err
	}

	token1, err := client.Token(ctx, position.Token1)
	if err != nil {
		return err
	}

	poolAddress, err := client.PoolAddress(ctx, position.Token0, position.Token1, position.Fee)
	if err != nil {
		return err
	}

	pool, err := client.Pool(ctx, poolAddress)
	if err != nil {
		return err
	}

	amount0, amount1, err := position.Amounts(pool.SqrtPriceX96)
	if err != nil {
		return err
	}

	status := "in range"
	if pool.Tick < position.TickLower || pool.Tick >= position.TickUpper {
		status = "out of range"
	}

	fmt.Printf("%s\n", position)
	fmt.Printf("  POOL:   %s (tick %d, %s)\n", poolAddress.Hex(), pool.Tick, status)
	fmt.Printf("  HOLDS:  %s %s + %s %s\n",
		token0.FormatRaw(amount0), token0.Symbol, token1.FormatRaw(amount1), token1.Symbol)

	owner, err := client.PositionOwner(ctx, position.TokenID)
	if err != nil {
		return err
	}

	fee0, fee1, err := client.UncollectedFees(ctx, position.TokenID, owner)
	if err != nil {
		return err
	}

	fmt.Printf("  FEES:   %s %s + %s %s\n",
		token0.FormatRaw(fee0), token0.Symbol, token1.FormatRaw(fee1), token1.Symbol)

	return nil
}

// go run ./cmd/bbgo uniswap positions --session=bsc
var uniswapPositionsCmd = &cobra.Command{
	Use:          "positions",
	Short:        "List the v3 liquidity positions of the session account",
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := context.Background()

		environ, session, client, err := newUniswapClient(ctx, cmd)
		if err != nil {
			return err
		}

		defer environ.CloseChainSessions()

		showAll, err := cmd.Flags().GetBool("all")
		if err != nil {
			return err
		}

		if !session.HasAddress() {
			return fmt.Errorf("chain session %s has no address configured", session.Name)
		}

		positions, err := client.PositionsOf(ctx, session.EVMAddress())
		if err != nil {
			return err
		}

		fmt.Printf("POSITIONS of %s on %s (%s)\n",
			session.AddressHex(), client.Deployment().Name, session.EVMChain().Name)

		for _, position := range positions {
			if position.Liquidity.Sign() == 0 && !showAll {
				continue
			}

			if err := printPosition(ctx, client, position); err != nil {
				return err
			}
		}

		return nil
	},
}

// go run ./cmd/bbgo uniswap mint --session=bsc --base=WBNB --quote=USDT --fee=500 \
//
//	--base-amount=0.1 --quote-amount=60 --lower=550 --upper=650 [--confirm]
var uniswapMintCmd = &cobra.Command{
	Use:          "mint",
	Short:        "Open a liquidity position (sends only with --confirm)",
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := context.Background()

		environ, session, client, err := newUniswapClient(ctx, cmd)
		if err != nil {
			return err
		}

		defer environ.CloseChainSessions()

		base, quote, err := resolvePair(ctx, cmd, session, "base", "quote")
		if err != nil {
			return err
		}

		flags := cmd.Flags()

		fee, err := flags.GetUint32("fee")
		if err != nil {
			return err
		}

		baseFlag, err := flags.GetString("base-amount")
		if err != nil {
			return err
		}

		quoteFlag, err := flags.GetString("quote-amount")
		if err != nil {
			return err
		}

		lower, err := flags.GetFloat64("lower")
		if err != nil {
			return err
		}

		upper, err := flags.GetFloat64("upper")
		if err != nil {
			return err
		}

		slippage, err := flags.GetInt("slippage")
		if err != nil {
			return err
		}

		confirm, err := flags.GetBool("confirm")
		if err != nil {
			return err
		}

		baseAmount, err := token.ParseAmount(baseFlag, base.Decimals)
		if err != nil {
			return err
		}

		quoteAmount, err := token.ParseAmount(quoteFlag, quote.Decimals)
		if err != nil {
			return err
		}

		pool, err := client.PoolOf(ctx, base.Address, quote.Address, fee)
		if err != nil {
			return err
		}

		baseIsToken0 := pool.Token0 == base.Address

		tickLower, tickUpper, err := v3.RangeTicks(
			lower, upper, baseIsToken0, base.Decimals, quote.Decimals, pool.TickSpacing)
		if err != nil {
			return err
		}

		req := v3.MintRequest{
			Pool:        pool.Address,
			TickLower:   tickLower,
			TickUpper:   tickUpper,
			Amount0:     baseAmount,
			Amount1:     quoteAmount,
			SlippageBps: slippage,
		}

		if !baseIsToken0 {
			req.Amount0, req.Amount1 = quoteAmount, baseAmount
		}

		plan, err := client.PlanMint(ctx, req)
		if err != nil {
			return err
		}

		// back to base and quote for the display
		orient := func(amount0, amount1 *big.Int) (*big.Int, *big.Int) {
			if baseIsToken0 {
				return amount0, amount1
			}

			return amount1, amount0
		}

		depositBase, depositQuote := orient(plan.Amount0, plan.Amount1)
		minBase, minQuote := orient(plan.Amount0Min, plan.Amount1Min)

		fmt.Printf("MINT %s/%s %.2f%% on %s (%s)\n", base.Symbol, quote.Symbol,
			v3.FeeTierFraction(pool.Fee)*100, client.Deployment().Name, session.EVMChain().Name)
		fmt.Printf("  ACCOUNT:  %s\n", session.AddressHex())
		fmt.Printf("  POOL:     %s\n", pool.Address.Hex())
		fmt.Printf("  SPOT:     %.8f\n", poolSpot(plan.Pool, base, quote))
		fmt.Printf("  TICKS:    [%d, %d]\n", tickLower, tickUpper)
		fmt.Printf("  DEPOSIT:  %s %s + %s %s\n",
			base.FormatRaw(depositBase), base.Symbol, quote.FormatRaw(depositQuote), quote.Symbol)
		fmt.Printf("  FLOOR:    %s %s + %s %s at %d bps of slippage\n",
			base.FormatRaw(minBase), base.Symbol, quote.FormatRaw(minQuote), quote.Symbol, slippage)

		if !confirm {
			fmt.Printf("\nnot sent. pass --confirm to mint.\n")
			return nil
		}

		result, err := client.Mint(ctx, req)
		if result != nil && result.Tx != nil {
			printResult(session, result.Tx)
		}

		if err != nil {
			return err
		}

		fmt.Printf("  TOKEN ID:  %s\n", result.TokenID)

		return nil
	},
}

// go run ./cmd/bbgo uniswap withdraw --session=bsc --id=123 [--confirm]
var uniswapWithdrawCmd = &cobra.Command{
	Use:          "withdraw",
	Short:        "Withdraw a liquidity position with its fees (sends only with --confirm)",
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := context.Background()

		environ, session, client, err := newUniswapClient(ctx, cmd)
		if err != nil {
			return err
		}

		defer environ.CloseChainSessions()

		idFlag, err := cmd.Flags().GetString("id")
		if err != nil {
			return err
		}

		slippage, err := cmd.Flags().GetInt("slippage")
		if err != nil {
			return err
		}

		confirm, err := cmd.Flags().GetBool("confirm")
		if err != nil {
			return err
		}

		tokenID, ok := new(big.Int).SetString(idFlag, 10)
		if !ok {
			return fmt.Errorf("--id must be a token id, got %q", idFlag)
		}

		position, err := client.Position(ctx, tokenID, nil)
		if err != nil {
			return err
		}

		if err := printPosition(ctx, client, position); err != nil {
			return err
		}

		if !confirm {
			fmt.Printf("\nnot sent. pass --confirm to withdraw.\n")
			return nil
		}

		result, err := client.Withdraw(ctx, tokenID, slippage)
		if result != nil && result.Tx != nil {
			printResult(session, result.Tx)
		}

		if err != nil {
			return err
		}

		token0, err := client.Token(ctx, position.Token0)
		if err != nil {
			return err
		}

		token1, err := client.Token(ctx, position.Token1)
		if err != nil {
			return err
		}

		fmt.Printf("  WITHDRAWN: %s %s + %s %s\n",
			token0.FormatRaw(result.Principal0), token0.Symbol, token1.FormatRaw(result.Principal1), token1.Symbol)
		fmt.Printf("  FEES:      %s %s + %s %s\n",
			token0.FormatRaw(result.Fee0), token0.Symbol, token1.FormatRaw(result.Fee1), token1.Symbol)

		return nil
	},
}
