package grpc

import financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"

// TqmSampleShipmentHandler implements financev1.TqmSampleShipmentServiceServer.
// ponytail: stub, every RPC returns Unimplemented until Q022 adds the shipment use cases.
type TqmSampleShipmentHandler struct {
	financev1.UnimplementedTqmSampleShipmentServiceServer
}
