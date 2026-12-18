package sdkserver

import (
	sdkalpha "agones.dev/agones/pkg/sdk/alpha"
)

// alpha is the alpha SDK service. Agones 1.63 removed player tracking, the
// last thing in it, and left the service empty but registered over gRPC: a
// call that an older SDK makes is answered Unimplemented, as upstream does.
// Upstream: cmd/sdk-server/main.go.
type alpha struct {
	sdkalpha.UnimplementedSDKServer
}
