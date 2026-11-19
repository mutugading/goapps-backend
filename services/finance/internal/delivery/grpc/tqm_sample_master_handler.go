package grpc

import financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"

// TqmSampleMasterHandler implements financev1.TqmSampleMasterServiceServer.
// Skeleton: every RPC returns Unimplemented until the master tasks land.
type TqmSampleMasterHandler struct {
	financev1.UnimplementedTqmSampleMasterServiceServer
}

// NewTqmSampleMasterHandler constructs a TqmSampleMasterHandler.
func NewTqmSampleMasterHandler() *TqmSampleMasterHandler {
	return &TqmSampleMasterHandler{}
}
