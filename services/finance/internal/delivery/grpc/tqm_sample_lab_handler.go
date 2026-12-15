package grpc

import financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"

// TqmSampleLabHandler implements financev1.TqmSampleLabServiceServer.
// ponytail: stub, every RPC returns Unimplemented until Q020 adds the lab use cases.
type TqmSampleLabHandler struct {
	financev1.UnimplementedTqmSampleLabServiceServer
}
