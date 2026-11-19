package grpc

import financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"

// TqmSampleRequestHandler implements financev1.TqmSampleRequestServiceServer.
// Skeleton: every RPC returns Unimplemented until the request tasks land.
type TqmSampleRequestHandler struct {
	financev1.UnimplementedTqmSampleRequestServiceServer
}

// NewTqmSampleRequestHandler constructs a TqmSampleRequestHandler.
func NewTqmSampleRequestHandler() *TqmSampleRequestHandler {
	return &TqmSampleRequestHandler{}
}
