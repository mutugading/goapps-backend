package grpc

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"
)

func TestTqmSamplePermissionMap(t *testing.T) {
	descs := []struct {
		name    string
		methods []string
	}{
		{financev1.TqmSampleMasterService_ServiceDesc.ServiceName, nil},
		{financev1.TqmSampleRequestService_ServiceDesc.ServiceName, nil},
	}
	for _, m := range financev1.TqmSampleMasterService_ServiceDesc.Methods {
		descs[0].methods = append(descs[0].methods, m.MethodName)
	}
	for _, m := range financev1.TqmSampleRequestService_ServiceDesc.Methods {
		descs[1].methods = append(descs[1].methods, m.MethodName)
	}
	for _, d := range descs {
		assert.NotEmpty(t, d.methods, d.name)
		for _, method := range d.methods {
			got := getRequiredPermission("/" + d.name + "/" + method)
			assert.True(t, strings.HasPrefix(got, "finance.tqmsample."), "%s/%s -> %q", d.name, method, got)
		}
	}
	assert.Equal(t, "finance.tqmsample.supplier.delete", getRequiredPermission("/finance.v1.TqmSampleMasterService/DeactivateTqmSampleSupplier"))
	assert.Equal(t, "finance.tqmsample.request.view", getRequiredPermission("/finance.v1.TqmSampleRequestService/ListTqmSampleRequestHistory"))
	assert.Equal(t, "finance.tqmsample.request.approve", getRequiredPermission("/finance.v1.TqmSampleRequestService/ApproveTqmSampleRequest"))
}
