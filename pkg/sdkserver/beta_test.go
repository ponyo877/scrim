package sdkserver

import (
	"context"
	"net"
	"testing"

	"agones.dev/agones/pkg/sdk"
	sdkalpha "agones.dev/agones/pkg/sdk/alpha"
	sdkbeta "agones.dev/agones/pkg/sdk/beta"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestTheBetaServiceAnswersAsTheStableOneDoes(t *testing.T) {
	ctx := context.Background()
	s := sidecarFor(withCounter("1", counter{10, 100}))
	b := beta{stable: s}

	// A count and a capacity left out stay left out on the way through.
	got, err := b.UpdateCounter(ctx, &sdkbeta.UpdateCounterRequest{CounterUpdateRequest: &sdkbeta.CounterUpdateRequest{Name: "players", CountDiff: 5}})
	require.NoError(t, err)
	assert.Equal(t, &sdkbeta.Counter{Name: "players", Count: 15, Capacity: 100}, got)

	_, err = b.UpdateCounter(ctx, &sdkbeta.UpdateCounterRequest{CounterUpdateRequest: &sdkbeta.CounterUpdateRequest{Name: "players", Capacity: wrapperspb.Int64(-1)}})
	_, stable := s.UpdateCounter(ctx, &sdk.UpdateCounterRequest{CounterUpdateRequest: &sdk.CounterUpdateRequest{Name: "players", Capacity: wrapperspb.Int64(-1)}})
	assert.EqualError(t, err, stable.Error())

	_, err = b.UpdateList(ctx, &sdkbeta.UpdateListRequest{List: &sdkbeta.List{Name: "rooms"}, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"size"}}})
	_, stable = s.UpdateList(ctx, &sdk.UpdateListRequest{List: &sdk.List{Name: "rooms"}, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"size"}}})
	assert.EqualError(t, err, stable.Error(), "the wording names the fields of the stable List, as upstream's does")

	_, err = b.UpdateCounter(ctx, &sdkbeta.UpdateCounterRequest{})
	assert.EqualError(t, err, "invalid argument. CounterUpdateRequest: <nil> cannot be nil")
}

// An SDK from before Agones 1.63 still calls the alpha service for player
// tracking. The service is there, empty, and says so.
func TestTheAlphaServiceAnswersAnOldCallUnimplemented(t *testing.T) {
	listener := bufconn.Listen(1 << 16)
	server := grpc.NewServer()
	sdkalpha.RegisterSDKServer(server, alpha{})
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	dial := func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }
	conn, err := grpc.NewClient("passthrough:///sdk", grpc.WithContextDialer(dial), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	err = conn.Invoke(context.Background(), "/agones.dev.sdk.alpha.SDK/GetPlayerCount", &emptypb.Empty{}, &emptypb.Empty{})
	assert.Equal(t, codes.Unimplemented, status.Code(err), "%v", err)
}
