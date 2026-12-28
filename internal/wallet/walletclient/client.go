package walletclient

import (
	"fmt"
	"time"

	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/grpcx"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

const serviceConfig = `{
	"loadBalancingConfig": [{"round_robin": {}}],
	"methodConfig": [{
		"name": [
			{"service": "wallet.v1.WalletService", "method": "GetWallet"},
			{"service": "wallet.v1.WalletService", "method": "GetBalance"},
			{"service": "wallet.v1.WalletService", "method": "DescribeWallet"},
			{"service": "wallet.v1.WalletService", "method": "ListEntries"},
			{"service": "wallet.v1.WalletService", "method": "CreateQuote"},
			{"service": "wallet.v1.WalletService", "method": "GetQuote"}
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
			{"service": "wallet.v1.WalletService", "method": "Deposit"},
			{"service": "wallet.v1.WalletService", "method": "ConvertQuote"},
			{"service": "wallet.v1.WalletService", "method": "PlaceHold"},
			{"service": "wallet.v1.WalletService", "method": "CaptureHold"},
			{"service": "wallet.v1.WalletService", "method": "ReleaseHold"}
		],
		"retryPolicy": {
			"maxAttempts": 3,
			"initialBackoff": "0.2s",
			"maxBackoff": "2s",
			"backoffMultiplier": 2,
			"retryableStatusCodes": ["UNAVAILABLE", "ABORTED"]
		}
	}],
	"retryThrottling": {"maxTokens": 10, "tokenRatio": 0.1}
}`

type Client struct {
	walletv1.WalletServiceClient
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
		return nil, fmt.Errorf("wallet client: %w", err)
	}
	return &Client{WalletServiceClient: walletv1.NewWalletServiceClient(conn), conn: conn}, nil
}

func (c *Client) Close() error {
	return c.conn.Close()
}
