package remote

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	hpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"

	"github.com/thought-machine/please/src/core"
)

// metadataHealth is a health server that records the incoming metadata of every Check request.
type metadataHealth struct {
	hpb.UnimplementedHealthServer
	md metadata.MD
}

func (h *metadataHealth) Check(ctx context.Context, _ *hpb.HealthCheckRequest) (*hpb.HealthCheckResponse, error) {
	h.md, _ = metadata.FromIncomingContext(ctx)
	return &hpb.HealthCheckResponse{Status: hpb.HealthCheckResponse_SERVING}, nil
}

func TestGRPCMetadata(t *testing.T) {
	h := &metadataHealth{}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := grpc.NewServer()
	hpb.RegisterHealthServer(s, h)
	go s.Serve(lis)
	t.Cleanup(s.Stop)

	config := core.DefaultConfiguration()
	config.Remote.GRPCMetadata = []string{
		"Mettle-Client-Type=please",
	}
	c := &Client{
		// These fields aren't relevant to the test; just required to successfully send a gRPC request.
		state: core.NewBuildState(config),
		stats: newStatsHandler(),
	}
	opts, err := c.dialOpts()
	require.NoError(t, err)
	conn, err := grpc.NewClient(lis.Addr().String(), append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()))...)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })

	_, err = hpb.NewHealthClient(conn).Check(t.Context(), &hpb.HealthCheckRequest{})
	require.NoError(t, err)

	// Note that the header gets converted to lowercase
	assert.Equal(t, []string{"please"}, h.md.Get("mettle-client-type"))
}
