package grpc

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"
	appkypdoc "github.com/mutugading/goapps-backend/services/finance/internal/application/kypdocument"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/customer"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/kyp"
)

// kypDocStub is an in-memory kyp.DocumentRepository holding one revision.
type kypDocStub struct {
	rev   *kyp.Revision
	saved *kyp.Content
}

func (s *kypDocStub) Create(_ context.Context, name string, h kyp.Header, _ string) (*kyp.Document, error) {
	s.rev = &kyp.Revision{ID: 1, KypID: 7, KypName: name, Status: kyp.StatusDraft, Header: h}
	return &kyp.Document{ID: 7, Name: name, LatestStatus: kyp.StatusDraft, HasDraft: true, RevisionCount: 1}, nil
}

func (s *kypDocStub) List(context.Context, kyp.DocumentFilter) ([]*kyp.Document, int64, error) {
	return []*kyp.Document{{ID: 7, Name: "HELIOS-2", LatestStatus: kyp.StatusReleased}}, 1, nil
}

func (s *kypDocStub) Get(context.Context, int64) (*kyp.Document, []kyp.RevisionSummary, error) {
	return nil, nil, kyp.ErrKypNotFound
}

func (s *kypDocStub) GetRevision(_ context.Context, _ int64, revNo int32) (*kyp.Revision, error) {
	if s.rev == nil || revNo != s.rev.RevNo {
		return nil, kyp.ErrRevisionNotFound
	}
	return s.rev, nil
}

func (s *kypDocStub) SaveDraft(_ context.Context, _ int64, _ int32, c kyp.Content, _ string) (*kyp.Revision, error) {
	if s.rev == nil {
		return nil, kyp.ErrRevisionNotFound
	}
	if err := s.rev.Status.EnsureEditable(); err != nil {
		return nil, err
	}
	s.saved = &c
	s.rev.Header, s.rev.Materials, s.rev.Steps, s.rev.Packing = c.Header, c.Materials, c.Steps, c.Packing
	return s.rev, nil
}

type kypCustomerStub struct{ c *customer.Customer }

func (s kypCustomerStub) GetByCode(context.Context, string) (*customer.Customer, error) {
	if s.c == nil {
		return nil, customer.ErrNotFound
	}
	return s.c, nil
}

func newKypDocHandler(t *testing.T, repo *kypDocStub, cust appkypdoc.CustomerReader) *KypHandler {
	t.Helper()
	h, err := NewKypHandler(appkypdoc.NewService(repo, cust))
	require.NoError(t, err)
	return h
}

func helios2SaveRequest() *financev1.SaveRevisionRequest {
	return &financev1.SaveRevisionRequest{
		KypId: 7, RevNo: 0,
		Header: &financev1.KypHeaderData{ClassificationCode: "DOPEDYED", CustomerName: "typed"},
		Materials: []*financev1.KypMaterialData{
			{RefKey: "ATY1", GroupNo: 1, MaterialTypeCode: "ATY", Denier: 1800, Filament: 432, ShadeName: "ALIMA GY + GUNMETAL GY"},
			{RefKey: "ATY2", GroupNo: 1, MaterialTypeCode: "ATY", Denier: 1800, Filament: 432, ShadeName: "GUNMETAL GY + JET BLACK"},
		},
		Steps: []*financev1.KypStepData{
			{Label: "A", ProcessTypeCode: "CABLING", Tpm: "210", TwistDirection: financev1.KypTwistDirection_KYP_TWIST_DIRECTION_S,
				Inputs: []*financev1.KypStepSourceData{
					{SourceType: financev1.KypSourceType_KYP_SOURCE_TYPE_MATERIAL, SourceRef: "ATY1", Ends: 1,
						Position: financev1.KypInputPosition_KYP_INPUT_POSITION_TOP},
					{SourceType: financev1.KypSourceType_KYP_SOURCE_TYPE_MATERIAL, SourceRef: "ATY2", Ends: 1,
						Position: financev1.KypInputPosition_KYP_INPUT_POSITION_BOTTOM},
				}},
			{Label: "C", ProcessTypeCode: "SUPERBA_HEATSET",
				Inputs:   []*financev1.KypStepSourceData{{SourceType: financev1.KypSourceType_KYP_SOURCE_TYPE_STEP, SourceRef: "A", Ends: 1}},
				Machines: []*financev1.KypStepMachineData{{MachineId: "00000000-0000-4000-8000-00000000c003"}},
				Params:   []*financev1.KypStepParamData{{Label: "TEMP", Value: "115", Unit: "C"}}},
		},
		Packing: &financev1.KypPackingData{PackingWeightKg: "2"},
	}
}

func TestKypHandler_CreateAndSave(t *testing.T) {
	repo := &kypDocStub{}
	h := newKypDocHandler(t, repo, kypCustomerStub{})
	ctx := context.Background()

	cr, err := h.CreateKyp(ctx, &financev1.CreateKypRequest{Name: " HELIOS-2 ", Header: &financev1.KypHeaderData{}})
	require.NoError(t, err)
	require.True(t, cr.GetBase().GetIsSuccess(), cr.GetBase().GetMessage())
	assert.Equal(t, "HELIOS-2", cr.GetData().GetName())
	assert.Equal(t, financev1.KypRevisionStatus_KYP_REVISION_STATUS_DRAFT, cr.GetRevision().GetStatus())

	sr, err := h.SaveRevision(ctx, helios2SaveRequest())
	require.NoError(t, err)
	require.True(t, sr.GetBase().GetIsSuccess(), sr.GetBase().GetMessage())
	d := sr.GetData()
	assert.Equal(t, "ATY 1800/432 ALIMA GY + GUNMETAL GY", d.GetMaterials()[0].GetMaterialDisplayName())
	assert.Equal(t, "typed", d.GetHeader().GetCustomerName(), "free-text customer kept (KD-08)")
	require.Len(t, d.GetSteps(), 2)
	a := d.GetSteps()[0]
	assert.Equal(t, financev1.KypInputPosition_KYP_INPUT_POSITION_BOTTOM, a.GetInputs()[1].GetPosition())
	assert.Equal(t, financev1.KypTwistDirection_KYP_TWIST_DIRECTION_S, a.GetTwistDirection())
	c := d.GetSteps()[1]
	assert.Equal(t, financev1.KypSourceType_KYP_SOURCE_TYPE_STEP, c.GetInputs()[0].GetSourceType())
	assert.Len(t, c.GetMachines(), 1)
	assert.Len(t, c.GetParams(), 1)
}

func TestKypHandler_SaveRejectsCycle(t *testing.T) {
	repo := &kypDocStub{rev: &kyp.Revision{ID: 1, KypID: 7, Status: kyp.StatusDraft}}
	h := newKypDocHandler(t, repo, kypCustomerStub{})
	req := helios2SaveRequest()
	req.Steps[0].Inputs = append(req.Steps[0].Inputs, &financev1.KypStepSourceData{
		SourceType: financev1.KypSourceType_KYP_SOURCE_TYPE_STEP, SourceRef: "C", Ends: 1})
	r, err := h.SaveRevision(context.Background(), req)
	require.NoError(t, err)
	assert.False(t, r.GetBase().GetIsSuccess())
	assert.Equal(t, "400", r.GetBase().GetStatusCode())
	assert.Contains(t, r.GetBase().GetMessage(), "cycle")
	assert.Nil(t, repo.saved)
}

func TestKypHandler_SaveReleasedConflict(t *testing.T) {
	repo := &kypDocStub{rev: &kyp.Revision{ID: 1, KypID: 7, Status: kyp.StatusReleased}}
	h := newKypDocHandler(t, repo, kypCustomerStub{})
	r, err := h.SaveRevision(context.Background(), helios2SaveRequest())
	require.NoError(t, err)
	assert.Equal(t, "409", r.GetBase().GetStatusCode())
}

func TestKypHandler_SaveCustomerSnapshot(t *testing.T) {
	cust := customer.Reconstruct(customer.ReconstructParams{ID: 1, Code: "C001", Name: "BROTHER INDUSTRIES", IsActive: true})
	repo := &kypDocStub{rev: &kyp.Revision{ID: 1, KypID: 7, Status: kyp.StatusDraft}}
	h := newKypDocHandler(t, repo, kypCustomerStub{c: cust})
	req := helios2SaveRequest()
	req.Header.CustomerCode, req.Header.CustomerName = "C001", "whatever"
	r, err := h.SaveRevision(context.Background(), req)
	require.NoError(t, err)
	require.True(t, r.GetBase().GetIsSuccess(), r.GetBase().GetMessage())
	assert.Equal(t, "BROTHER INDUSTRIES", r.GetData().GetHeader().GetCustomerName())

	h = newKypDocHandler(t, repo, kypCustomerStub{})
	r, err = h.SaveRevision(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "400", r.GetBase().GetStatusCode(), "unknown customer code")
}

func TestKypHandler_ValidationAndReads(t *testing.T) {
	h := newKypDocHandler(t, &kypDocStub{}, kypCustomerStub{})
	ctx := context.Background()

	r, err := h.SaveRevision(ctx, &financev1.SaveRevisionRequest{KypId: 0})
	require.NoError(t, err)
	assert.False(t, r.GetBase().GetIsSuccess(), "protovalidate rejects kyp_id 0 / missing header")

	g, err := h.GetKyp(ctx, &financev1.GetKypRequest{KypId: 5})
	require.NoError(t, err)
	assert.Equal(t, "404", g.GetBase().GetStatusCode())

	gr, err := h.GetRevision(ctx, &financev1.GetRevisionRequest{KypId: 5, RevNo: 0})
	require.NoError(t, err)
	assert.Equal(t, "404", gr.GetBase().GetStatusCode())

	l, err := h.ListKyps(ctx, &financev1.ListKypsRequest{Page: 1, PageSize: 10,
		Status: financev1.KypRevisionStatus_KYP_REVISION_STATUS_RELEASED})
	require.NoError(t, err)
	require.True(t, l.GetBase().GetIsSuccess(), l.GetBase().GetMessage())
	assert.Equal(t, financev1.KypRevisionStatus_KYP_REVISION_STATUS_RELEASED, l.GetData()[0].GetLatestStatus())
	assert.Equal(t, int64(1), l.GetPagination().GetTotalItems())
}

func TestKypHandler_K005RPCsUnimplemented(t *testing.T) {
	h := newKypDocHandler(t, &kypDocStub{}, kypCustomerStub{})
	_, err := h.ReleaseRevision(context.Background(), &financev1.ReleaseRevisionRequest{KypId: 1})
	assert.Equal(t, codes.Unimplemented, status.Code(err))
	_, err = h.DeleteDraftRevision(context.Background(), &financev1.DeleteDraftRevisionRequest{KypId: 1})
	assert.Equal(t, codes.Unimplemented, status.Code(err))
}
