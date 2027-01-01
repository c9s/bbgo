package grpc

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/pb"
	"github.com/c9s/bbgo/pkg/types"
)

// QueryOrder queries one order from the exchange of the session.
func (s *UserDataService) QueryOrder(ctx context.Context, request *pb.QueryOrderRequest) (*pb.QueryOrderResponse, error) {
	session, err := s.querySession(request.Session)
	if err != nil {
		return nil, err
	}

	// some adapters reject a query with both ids, the others pick one of them
	if (len(request.Id) == 0) == (len(request.ClientOrderId) == 0) {
		return nil, status.Error(codes.InvalidArgument, "exactly one of id and client_order_id is required")
	}

	service, ok := session.Exchange.(types.ExchangeOrderQueryService)
	if !ok {
		return nil, unsupportedQuery(session, "QueryOrder")
	}

	query := types.OrderQuery{
		Symbol:        request.Symbol,
		OrderID:       request.Id,
		ClientOrderID: request.ClientOrderId,
	}
	// An id that is not a number is the exchange's own id. Adapters read it from
	// either field.
	if _, err := strconv.ParseUint(request.Id, 10, 64); err != nil {
		query.OrderUUID = request.Id
	}

	order, err := service.QueryOrder(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query order: %w", err)
	}
	if order == nil {
		return nil, status.Error(codes.NotFound, "order not found")
	}

	return &pb.QueryOrderResponse{Order: TransOrder(session, *order)}, nil
}

// QueryOpenOrders queries the open orders from the exchange of the session.
func (s *UserDataService) QueryOpenOrders(ctx context.Context, request *pb.QueryOpenOrdersRequest) (*pb.QueryOpenOrdersResponse, error) {
	session, err := s.querySession(request.Session)
	if err != nil {
		return nil, err
	}

	if len(request.Symbol) == 0 {
		return nil, errSymbolRequired
	}

	orders, err := session.Exchange.QueryOpenOrders(ctx, request.Symbol)
	if err != nil {
		return nil, fmt.Errorf("failed to query open orders: %w", err)
	}

	return &pb.QueryOpenOrdersResponse{Orders: transOrders(session, orders)}, nil
}

// QueryClosedOrders queries the closed orders from the exchange of the session.
func (s *UserDataService) QueryClosedOrders(ctx context.Context, request *pb.QueryClosedOrdersRequest) (*pb.QueryClosedOrdersResponse, error) {
	session, err := s.querySession(request.Session)
	if err != nil {
		return nil, err
	}

	if len(request.Symbol) == 0 {
		return nil, errSymbolRequired
	}

	// adapters do not agree on what a zero since means
	since, until, err := queryTimeRange(request.StartTime, request.EndTime)
	if err != nil {
		return nil, err
	}
	if since == nil {
		return nil, status.Error(codes.InvalidArgument, "start_time is required")
	}
	if until == nil {
		now := time.Now()
		until = &now
	}

	service, ok := session.Exchange.(types.ExchangeTradeHistoryService)
	if !ok {
		return nil, unsupportedQuery(session, "QueryClosedOrders")
	}

	orders, err := service.QueryClosedOrders(ctx, request.Symbol, *since, *until, request.LastOrderId)
	if err != nil {
		return nil, fmt.Errorf("failed to query closed orders: %w", err)
	}

	return &pb.QueryClosedOrdersResponse{Orders: transOrders(session, orders)}, nil
}

// QueryTrades queries the trades from the exchange of the session.
func (s *UserDataService) QueryTrades(ctx context.Context, request *pb.QueryTradesRequest) (*pb.QueryTradesResponse, error) {
	session, err := s.querySession(request.Session)
	if err != nil {
		return nil, err
	}

	if len(request.Symbol) == 0 {
		return nil, errSymbolRequired
	}

	if request.Limit < 0 {
		return nil, status.Error(codes.InvalidArgument, "limit can not be negative")
	}

	since, until, err := queryTimeRange(request.StartTime, request.EndTime)
	if err != nil {
		return nil, err
	}

	service, ok := session.Exchange.(types.ExchangeTradeHistoryService)
	if !ok {
		return nil, unsupportedQuery(session, "QueryTrades")
	}

	trades, err := service.QueryTrades(ctx, request.Symbol, &types.TradeQueryOptions{
		StartTime:   since,
		EndTime:     until,
		Limit:       request.Limit,
		LastTradeID: request.LastTradeId,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to query trades: %w", err)
	}

	resp := &pb.QueryTradesResponse{}
	for _, trade := range trades {
		resp.Trades = append(resp.Trades, TransTrade(session, trade))
	}
	return resp, nil
}

var errSymbolRequired = status.Error(codes.InvalidArgument, "symbol is required")

func unsupportedQuery(session *bbgo.ExchangeSession, method string) error {
	return status.Errorf(codes.Unimplemented, "exchange %s does not support %s", session.ExchangeName, method)
}

func (s *UserDataService) querySession(name string) (*bbgo.ExchangeSession, error) {
	if len(name) == 0 {
		return nil, status.Error(codes.InvalidArgument, "session is required")
	}

	session, ok := s.Environ.Session(name)
	if !ok {
		return nil, status.Errorf(codes.NotFound, "session %s not found", name)
	}
	return session, nil
}

// queryTimeRange converts a range in unix milliseconds. A zero time is not set
// and converts to nil.
func queryTimeRange(startTime, endTime int64) (since, until *time.Time, err error) {
	if startTime < 0 || endTime < 0 {
		return nil, nil, status.Error(codes.InvalidArgument, "start_time and end_time can not be negative")
	}

	if startTime > 0 {
		t := time.UnixMilli(startTime)
		since = &t
	}

	if endTime > 0 {
		if since == nil {
			return nil, nil, status.Error(codes.InvalidArgument, "end_time requires start_time")
		}
		if endTime < startTime {
			return nil, nil, status.Error(codes.InvalidArgument, "end_time is before start_time")
		}
		t := time.UnixMilli(endTime)
		until = &t
	}

	return since, until, nil
}

func transOrders(session *bbgo.ExchangeSession, orders []types.Order) (pbOrders []*pb.Order) {
	for _, order := range orders {
		pbOrders = append(pbOrders, TransOrder(session, order))
	}
	return pbOrders
}
