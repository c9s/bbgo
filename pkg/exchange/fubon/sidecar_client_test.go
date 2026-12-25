package fubon

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/c9s/bbgo/pkg/exchange/fubon/fubonpb"
)

type tokenSidecar struct {
	fubonpb.UnimplementedSidecarServer
	mu        sync.Mutex
	refreshes []bool
	block     bool
}

func (s *tokenSidecar) GetMarketDataToken(ctx context.Context, req *fubonpb.GetMarketDataTokenRequest) (*fubonpb.GetMarketDataTokenResponse, error) {
	s.mu.Lock()
	s.refreshes = append(s.refreshes, req.Refresh)
	s.mu.Unlock()
	if s.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &fubonpb.GetMarketDataTokenResponse{Token: "private-token"}, nil
}

func startSidecar(t *testing.T, server *tokenSidecar) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "fb-")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	lis, err := net.Listen("unix", socket)
	if err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("Unix sockets are blocked: %v", err)
		}
		require.NoError(t, err)
	}
	grpcServer := grpc.NewServer()
	fubonpb.RegisterSidecarServer(grpcServer, server)
	go grpcServer.Serve(lis)
	t.Cleanup(grpcServer.Stop)
	return socket
}

func TestSidecarToken(t *testing.T) {
	s := &tokenSidecar{}
	get := newTokenFunc(startSidecar(t, s))
	token, err := get(context.Background(), false)
	require.NoError(t, err)
	require.Equal(t, "private-token", token)
	token, err = get(context.Background(), true)
	require.NoError(t, err)
	require.Equal(t, "private-token", token)
	s.mu.Lock()
	defer s.mu.Unlock()
	require.Equal(t, []bool{false, true}, s.refreshes)
}

func TestSidecarFailures(t *testing.T) {
	_, err := newTokenFunc("")(context.Background(), false)
	require.ErrorContains(t, err, "FUBON_SIDECAR_SOCKET")
	require.ErrorContains(t, err, "start the sidecar")
}

func TestSidecarNoListenerAndDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := newTokenFunc("/tmp/fubon-no-listener")(ctx, false)
	require.ErrorContains(t, err, "fubon sidecar at /tmp/fubon-no-listener")
	s := &tokenSidecar{block: true}
	get := newTokenFunc(startSidecar(t, s))
	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	_, err = get(ctx2, false)
	require.Error(t, err)
	require.Equal(t, codes.DeadlineExceeded, status.Code(err))
	require.NotContains(t, err.Error(), "private-token")
}
