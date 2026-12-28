package transferclient

import (
	"fmt"
	"time"

	transferv1 "github.com/theaveasso/cnpg/gen/transfer/v1"
	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

const serviceConfig = `{
	"loadBalancingConfig": [{"round_robin": {}}],
	"methodConfig": [{
		"name": [
			{"service": "transfer.v1.TransferService", "method": "GetTransfer"},
			{"service": "transfer.v1.TransferService", "method": "ListTransfers"},
			{"service": "transfer.v1.TransferService", "method": "GetLimits"}
		],
		"retryPolicy": {
			"maxAttempts": 3,
			"initialBackoff": "0.1s",
			"maxBackoff": "1s",
			"backoffMultiplier": 2,
			"retryableStatusCodes": ["UNAVAILABLE"]
		}
	}, {
		"name": [
			{"service": "transfer.v1.TransferService", "method": "CreateTransfer"},
			{"service": "transfer.v1.TransferService", "method": "RefundTransfer"}
		],
		"retryPolicy": {
			"maxAttempts": 2,
			"initialBackoff": "0.2s",
			"maxBackoff": "2s",
			"backoffMultiplier": 2,
			"retryableStatusCodes": ["UNAVAILABLE", "ABORTED"]
		}
	}],
	"retryThrottling": {"maxTokens": 10, "tokenRatio": 0.1}
}`

type Client struct {
	transferv1.TransferServiceClient
	conn *grpc.ClientConn
}

// New calls the service at target. creds prove who we are, and check who answers.
func New(target string, creds credentials.TransportCredentials, timeout time.Duration, opts ...grpc.DialOption) (*Client, error) {
	opts = append([]grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpcx.Reconnect(),
		grpc.WithDefaultServiceConfig(serviceConfig),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithChainUnaryInterceptor(grpcx.PropagateRequestID, grpcx.Deadline(timeout)),
	}, opts...)
	conn, err := grpc.NewClient(target, opts...)
	if err != nil {
		return nil, fmt.Errorf("transfer client: %w", err)
	}
	return &Client{TransferServiceClient: transferv1.NewTransferServiceClient(conn), conn: conn}, nil
}

func (c *Client) Close() error {
	return c.conn.Close()
}
