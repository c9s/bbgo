package v3

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// TestSubAccount walks a sub-account through its lifecycle: it creates one,
// moves 10 USDT into it and back, and deletes it. Recording it on the staging
// site needs 10 USDT in the main spot wallet.
//
// Replay answers every call to an endpoint with the last response recorded
// for it, so the assertions below hold for any response of the endpoint: the
// two transfers, in and out, are checked for what they have in common.
func TestSubAccount(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client, isRecording := newRecordedClient(t)
	service := client.SubAccountService

	settle := func() {
		// the transfers are processed asynchronously
		if isRecording {
			time.Sleep(2 * time.Second)
		}
	}

	_, err := service.NewGetSubAccountsRequest().Do(ctx)
	require.NoError(t, err)

	name := "bbgo-test-" + uuid.New().String()
	created, err := service.NewCreateSubAccountRequest().Name(name).Do(ctx)
	require.NoError(t, err)
	require.NotNil(t, created)
	require.NotEmpty(t, created.SN)
	if isRecording {
		assert.Equal(t, name, created.Name)
	} else {
		// the name is random, so the replayed one is the recorded name
		assert.True(t, strings.HasPrefix(created.Name, "bbgo-test-"), created.Name)
	}

	t.Cleanup(func() {
		client.SetSubAccount("")
		deleted, err := service.NewDeleteSubAccountRequest().Sn(created.SN).Do(context.Background())
		if assert.NoError(t, err, "delete sub-account %s", created.SN) {
			assert.Equal(t, created.SN, deleted.SN)
		}
	})

	t.Run("GetSubAccountRequest", func(t *testing.T) {
		got, err := service.NewGetSubAccountRequest(created.SN).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, created.SN, got.SN)
		assert.Equal(t, created.Name, got.Name)
	})

	amount := fixedpoint.NewFromInt(10)
	assertTransfer := func(t *testing.T, transfer *SubAccountTransfer) {
		require.NotNil(t, transfer)
		assert.NotEmpty(t, transfer.Sn)
		assert.Equal(t, "usdt", transfer.Currency)
		assert.Equal(t, amount, transfer.Amount)
		assert.False(t, transfer.CreatedAt.Time().IsZero())
		assert.ElementsMatch(t,
			[]string{MainAccountSN, created.SN},
			[]string{transfer.FromSubAccount.SN, transfer.ToSubAccount.SN})
	}

	t.Run("TransferToSubAccount", func(t *testing.T) {
		transfer, err := service.NewSubmitSubAccountTransferRequest().
			Currency("usdt").
			Amount(amount.String()).
			ToSN(created.SN).
			Do(ctx)
		require.NoError(t, err)
		assertTransfer(t, transfer)
		settle()
	})

	client.SetSubAccount(created.SN)

	t.Run("GetSubAccountBalances", func(t *testing.T) {
		accounts, err := client.NewGetWalletAccountsRequest(WalletTypeSpot).Do(ctx)
		require.NoError(t, err)

		var usdt *Account
		for i := range accounts {
			if accounts[i].Currency == "usdt" {
				usdt = &accounts[i]
			}
		}
		require.NotNil(t, usdt, "the sub-account has no usdt balance")
		assert.Equal(t, amount, usdt.Balance)
	})

	t.Run("MainAccountOnlyRequest", func(t *testing.T) {
		_, err := client.NewGetInternalTransferHistoryRequest(InternalTransferSideIn).Do(ctx)
		require.Error(t, err)
		assert.True(t, IsSubAccountNotAllowed(err), "expected the 2069 error, got %v", err)
	})

	t.Run("TransferToMain", func(t *testing.T) {
		transfer, err := service.NewSubmitSubAccountTransferRequest().
			Currency("usdt").
			Amount(amount.String()).
			ToSN(MainAccountSN).
			Do(ctx)
		require.NoError(t, err)
		assertTransfer(t, transfer)
		settle()
	})
}
