package e2e

import (
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	transferv1 "github.com/theaveasso/cnpg/gen/transfer/v1"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/mtls"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

func (s *system) checkCallers(t *testing.T) {
	t.Helper()
	const profiler = "/internal/debug/pprof/"
	https := []struct {
		server  string
		addr    string
		path    string
		callers []string
	}{
		{"auth", "AUTH_INTERNAL", "/v1/auth/me", []string{"gateway"}},
		{"auth", "AUTH_INTERNAL", "/internal/users/" + uuid.NewString(), []string{"notification"}},
		{"wallet", "WALLET_INTERNAL", "/v1/wallets/" + uuid.NewString(), []string{"gateway"}},
		{"webhook", "WEBHOOK_INTERNAL", "/v1/webhooks/endpoints", []string{"gateway"}},
		{"transfer", "TRANSFER_INTERNAL", "/internal/reviews", []string{"ops"}},
		{"auth", "AUTH_INTERNAL", profiler, []string{"ops"}},
		{"wallet", "WALLET_INTERNAL", profiler, []string{"ops"}},
		{"transfer", "TRANSFER_INTERNAL", profiler, []string{"ops"}},
		{"notification", "NOTIFICATION_INTERNAL", profiler, []string{"ops"}},
		{"webhook", "WEBHOOK_INTERNAL", profiler, []string{"ops"}},
		{"gateway", "GATEWAY_INTERNAL", profiler, []string{"ops"}},
	}
	type rpc struct {
		method  string
		callers []string
	}
	common := []rpc{
		{healthpb.Health_Check_FullMethodName, []string{"gateway", "ops"}},
		{reflectionpb.ServerReflection_ServerReflectionInfo_FullMethodName, []string{"ops"}},
	}
	wallet := []rpc{{healthpb.Health_Check_FullMethodName, []string{"gateway", "transfer", "ops"}}, common[1]}
	holds := []string{
		walletv1.WalletService_PlaceHold_FullMethodName, walletv1.WalletService_CaptureHold_FullMethodName,
		walletv1.WalletService_ReleaseHold_FullMethodName, walletv1.WalletService_DescribeWallet_FullMethodName,
	}
	for _, m := range walletv1.WalletService_ServiceDesc.Methods {
		method, callers := "/"+walletv1.WalletService_ServiceDesc.ServiceName+"/"+m.MethodName, []string{"gateway"}
		if slices.Contains(holds, method) {
			callers = []string{"transfer"}
		}
		wallet = append(wallet, rpc{method, callers})
	}
	transfer := common
	for _, m := range transferv1.TransferService_ServiceDesc.Methods {
		transfer = append(transfer, rpc{"/" + transferv1.TransferService_ServiceDesc.ServiceName + "/" + m.MethodName, []string{"gateway"}})
	}

	for _, name := range append([]string{"ops"}, services...) {
		id, err := mtls.Load(filepath.Join(s.dir, "secrets", "tls", name))
		if err != nil {
			t.Fatal(err)
		}
		for _, tt := range https {
			transport := id.Transport(tt.server)
			resp, err := (&http.Client{Transport: transport, Timeout: 10 * time.Second}).Get("https://" + s.addrs[tt.addr] + tt.path)
			if err != nil {
				t.Fatalf("%s asks %s for %s: %v", name, tt.server, tt.path, err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			transport.CloseIdleConnections()
			if got, want := resp.StatusCode != http.StatusForbidden, slices.Contains(tt.callers, name); got != want {
				t.Errorf("%s asks %s for %s: %d, want it allowed = %v", name, tt.server, tt.path, resp.StatusCode, want)
			}
		}
		for server, rpcs := range map[string][]rpc{"wallet": wallet, "transfer": transfer} {
			conn, err := grpc.NewClient(s.addrs[map[string]string{"wallet": "WALLET_GRPC", "transfer": "TRANSFER_GRPC"}[server]],
				grpc.WithTransportCredentials(id.GRPCClient(server)))
			if err != nil {
				t.Fatal(err)
			}
			for _, tt := range rpcs {
				code := status.Code(send(t, conn, tt.method))
				if code == codes.Unavailable {
					t.Fatalf("%s calls %s: %s", name, tt.method, code)
				}
				if got, want := code != codes.PermissionDenied, slices.Contains(tt.callers, name); got != want {
					t.Errorf("%s calls %s: %s, want it allowed = %v", name, tt.method, code, want)
				}
			}
			conn.Close()
		}
	}
}

func send(t *testing.T, conn *grpc.ClientConn, method string) error {
	t.Helper()
	stream, err := conn.NewStream(t.Context(), &grpc.StreamDesc{ServerStreams: true, ClientStreams: true}, method)
	if err != nil {
		return err
	}
	if err := stream.SendMsg(&emptypb.Empty{}); err != nil && err != io.EOF {
		return err
	}
	if err := stream.CloseSend(); err != nil {
		return err
	}
	for err == nil {
		err = stream.RecvMsg(&emptypb.Empty{})
	}
	if err == io.EOF {
		return nil
	}
	return err
}
