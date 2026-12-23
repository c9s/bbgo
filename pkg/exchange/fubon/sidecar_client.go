package fubon

import (
	"context"
	"fmt"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/c9s/bbgo/pkg/exchange/fubon/fubonapi"
	"github.com/c9s/bbgo/pkg/exchange/fubon/fubonpb"
)

// newTokenFunc returns a TokenFunc that asks the sidecar on the unix socket. It connects on first use.
// The deadline is the caller's: the sidecar answers nothing while the broker SDK waits.
func newTokenFunc(socket string) fubonapi.TokenFunc {
	var once sync.Once
	var client fubonpb.SidecarClient
	var dialErr error
	return func(ctx context.Context, refresh bool) (string, error) {
		if socket == "" {
			return "", fmt.Errorf("FUBON_SIDECAR_SOCKET is not set; start the sidecar (pkg/exchange/fubon/sidecar)")
		}
		once.Do(func() {
			conn, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				dialErr = err
				return
			}
			client = fubonpb.NewSidecarClient(conn)
		})
		if dialErr != nil {
			return "", fmt.Errorf("fubon sidecar at %s: %w", socket, dialErr)
		}
		resp, err := client.GetMarketDataToken(ctx, &fubonpb.GetMarketDataTokenRequest{Refresh: refresh})
		if err != nil {
			return "", fmt.Errorf("fubon sidecar at %s: %w", socket, err)
		}
		return resp.Token, nil
	}
}
