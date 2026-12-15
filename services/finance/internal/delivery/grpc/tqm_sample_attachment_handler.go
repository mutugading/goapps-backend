package grpc

import financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"

// TqmSampleAttachmentHandler implements financev1.TqmSampleAttachmentServiceServer.
// ponytail: stub, every RPC returns Unimplemented until Q027 adds the attachment use cases.
type TqmSampleAttachmentHandler struct {
	financev1.UnimplementedTqmSampleAttachmentServiceServer
}
