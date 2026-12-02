package main

import (
	"context"
	"log"
	"os"
	"time"

	flag "github.com/spf13/pflag"

	v3 "github.com/c9s/bbgo/pkg/exchange/max/maxapi/v3"
)

func waitWithdrawalsComplete(ctx context.Context, client *v3.Client, currency string, limit int) error {
	var lastState v3.WithdrawState
	for {
		withdrawals, err := client.NewGetWithdrawalHistoryRequest().
			Currency(currency).
			Limit(limit).
			Do(ctx)
		if err != nil {
			return err
		}

		pending := false
		for _, withdrawal := range withdrawals {
			if lastState == "" {
				log.Printf("-> %s", withdrawal.State)
			} else if withdrawal.State != lastState {
				log.Printf("%s -> %s", lastState, withdrawal.State)
				log.Printf("withdrawal %s %s: %s", withdrawal.Amount, withdrawal.Currency, withdrawal.State)
				log.Printf("\t%+v", withdrawal)
			}
			lastState = withdrawal.State

			if withdrawal.State == v3.WithdrawStateProcessing {
				pending = true
				log.Printf("there is a pending withdrawal request, waiting...")
			}
		}

		if !pending {
			break
		}

		time.Sleep(10 * time.Second)
	}

	return nil
}

func main() {
	var do bool
	var currency string
	var targetAddress string
	var amount float64
	flag.StringVar(&currency, "currency", "", "currency")
	flag.StringVar(&targetAddress, "targetAddress", "", "withdraw target address")
	flag.Float64Var(&amount, "amount", 0, "transfer amount")
	flag.BoolVar(&do, "do", false, "do")
	flag.Parse()

	key := os.Getenv("MAX_API_KEY")
	secret := os.Getenv("MAX_API_SECRET")

	if currency == "" {
		log.Fatal("--currency is required")
	}

	if targetAddress == "" {
		log.Fatal("--targetAddress is required")
	}

	if amount == 0.0 {
		log.Fatal("--amount can not be zero")
	}

	ctx := context.Background()

	// NewClient uses MAX_API_BASE_URL when it is set, the production API otherwise.
	maxRest := v3.NewClient()
	maxRest.Auth(key, secret)

	if err := waitWithdrawalsComplete(ctx, maxRest, currency, 1); err != nil {
		log.Fatal(err)
	}
	log.Printf("all withdrawals are sent, sending new withdrawal request...")

	addresses, err := maxRest.NewGetWithdrawalAddressesRequest().
		Currency(currency).Do(ctx)
	if err != nil {
		log.Fatal(err)
	}

	for _, address := range addresses {
		if address.Address == targetAddress {
			log.Printf("found address: %+v", address)
			if do {
				response, err := maxRest.NewWithdrawalRequest().
					Currency(currency).
					Amount(amount).
					AddressUUID(address.UUID).
					Do(ctx)
				if err != nil {
					log.Fatal(err)
				}
				log.Printf("withdrawal request response: %+v", response)
				break
			}
		}
	}

	if err := waitWithdrawalsComplete(ctx, maxRest, currency, 1); err != nil {
		log.Fatal(err)
	}
	log.Printf("all withdrawals are sent")
}
