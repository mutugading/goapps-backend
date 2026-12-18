// KYP document repository integration tests (K004). LOCAL PostgreSQL only, via
// internal/testutil/pgcontainer. Skipped unless INTEGRATION_TEST=true.
package postgres_test

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mutugading/goapps-backend/services/finance/internal/domain/kyp"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/kyp/kypfixture"
	"github.com/mutugading/goapps-backend/services/finance/internal/infrastructure/postgres"
)

// seedKypFixtureMasters adds the masters the PDF fixtures use beyond the K002 seed
// (process/material types, classification-less rows, machines).
func seedKypFixtureMasters(t *testing.T, db *postgres.DB) {
	t.Helper()
	ctx := context.Background()
	_, err := db.ExecContext(ctx, `
		INSERT INTO kyp_process_type (code, name, created_by) VALUES
			('CARPET_TWISTER', 'Carpet Twister', 't'), ('ASSEMBLY_WINDER', 'Assembly Winder', 't'), ('WASHING', 'Washing', 't')
		ON CONFLICT (code) DO NOTHING;
		INSERT INTO kyp_material_type (code, name, created_by) VALUES ('LOW_MELT_YARN', 'LOW MELT YARN', 't')
		ON CONFLICT (code) DO NOTHING;`)
	require.NoError(t, err)
	for id, code := range kypfixture.Machines {
		_, err := db.ExecContext(ctx, `INSERT INTO mst_machine (mc_id, mc_code, mc_name, created_by) VALUES ($1, $2, $2, 't')`, id, code)
		require.NoError(t, err)
	}
}

// err2str returns the error text of a SaveDraft call.
func err2str(_ *kyp.Revision, err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// canonDecimal drops trailing fractional zeros ("2.0" -> "2"), the form NUMERIC reads back in.
func canonDecimal(s string) string {
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

func saveFixture(t *testing.T, repo *postgres.KypDocumentRepository, name string, c kyp.Content) *kyp.Document {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, c.Normalize(), name)
	doc, err := repo.Create(ctx, name, kyp.Header{}, "rnd")
	require.NoError(t, err, name)
	_, err = repo.SaveDraft(ctx, doc.ID, 0, c, "rnd")
	require.NoError(t, err, name)
	return doc
}

func TestKypDocumentRepository_SaveAndGet_AllPDFs(t *testing.T) {
	db := newKypDB(t, "kyp_document_all")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	for name, c := range kypfixture.All() {
		t.Run(name, func(t *testing.T) {
			doc := saveFixture(t, repo, name, c)
			want := c
			require.NoError(t, want.Normalize())
			got, err := repo.GetRevision(ctx, doc.ID, 0)
			require.NoError(t, err)
			assert.Equal(t, kyp.StatusDraft, got.Status)
			assert.Equal(t, name, got.KypName)
			require.Len(t, got.Materials, len(want.Materials))
			require.Len(t, got.Steps, len(want.Steps))
			assert.Equal(t, canonDecimal(want.Packing.PackingWeightKg), got.Packing.PackingWeightKg, "decimals read back without trailing zeros")
			assert.Equal(t, want.Header.DevelopmentDate, got.Header.DevelopmentDate)
			assert.Equal(t, want.Header.ClassificationCode, got.Header.ClassificationCode)
			for i, s := range got.Steps {
				w := want.Steps[i]
				assert.Equal(t, w.Label, s.Label)
				assert.Equal(t, w.TPM, s.TPM)
				assert.Equal(t, w.TwistDirection, s.TwistDirection)
				assert.Equal(t, len(w.Inputs), len(s.Inputs), s.Label)
				assert.Equal(t, len(w.Params), len(s.Params), s.Label)
				assert.Equal(t, len(w.Machines), len(s.Machines), s.Label)
			}
			// The graph read back is still valid (round trip keeps the refs).
			assert.NoError(t, kyp.ValidateGraph(got.Materials, got.Steps))
		})
	}
}

func TestKypDocumentRepository_Helios2_Details(t *testing.T) {
	db := newKypDB(t, "kyp_document_helios")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	doc := saveFixture(t, repo, "HELIOS-2", kypfixture.Helios2())
	got, err := repo.GetRevision(ctx, doc.ID, 0)
	require.NoError(t, err)
	assert.Equal(t, "Dopedyed", got.Header.ClassificationName)
	assert.Equal(t, "ATY 1800/432 ALIMA GY + GUNMETAL GY", got.Materials[3].DisplayName())
	assert.Equal(t, "BASE POY", got.Materials[0].MaterialTypeName)
	b := got.Steps[1]
	require.Len(t, b.Inputs, 2)
	assert.Equal(t, kyp.SourceMaterial, b.Inputs[0].SourceType)
	assert.Equal(t, "ATY3", b.Inputs[0].SourceRef)
	assert.Equal(t, kyp.PositionTop, b.Inputs[0].Position)
	assert.Equal(t, kyp.SourceStep, b.Inputs[1].SourceType)
	assert.Equal(t, "A", b.Inputs[1].SourceRef)
	assert.Equal(t, kyp.PositionBottom, b.Inputs[1].Position)
	require.Len(t, got.Steps[2].Machines, 1)
	assert.Equal(t, "TVP-3", got.Steps[2].Machines[0].MachineCode)
	assert.Equal(t, "TRIAL WE USED POY 250/36 WITH DOUBLE CREAL PROCESS", got.Notes)
	assert.Equal(t, "rnd", *got.UpdatedBy)
}

func TestKypDocumentRepository_MachinesOrderedByCode(t *testing.T) {
	db := newKypDB(t, "kyp_document_machines")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)

	// LIZA stores TVP-3 before MCD-3; the read orders by mc_code.
	doc := saveFixture(t, repo, "LIZA", kypfixture.Liza())
	got, err := repo.GetRevision(context.Background(), doc.ID, 0)
	require.NoError(t, err)
	codes := []string{}
	for _, m := range got.Steps[2].Machines {
		codes = append(codes, m.MachineCode)
	}
	assert.Equal(t, []string{"MCD-3", "TVP-3"}, codes)
}

func TestKypDocumentRepository_SaveReplacesWhole(t *testing.T) {
	db := newKypDB(t, "kyp_document_replace")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	doc := saveFixture(t, repo, "BELMONT", kypfixture.Belmont())
	small := kypfixture.Liza()
	require.NoError(t, small.Normalize())
	saved, err := repo.SaveDraft(ctx, doc.ID, 0, small, "rnd2")
	require.NoError(t, err)
	assert.Len(t, saved.Steps, 3, "SaveDraft returns the revision read in its transaction")
	got, err := repo.GetRevision(ctx, doc.ID, 0)
	require.NoError(t, err)
	assert.Len(t, got.Materials, 2)
	assert.Len(t, got.Steps, 3)
	var orphans int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM kyp_step_input i JOIN kyp_revision r ON r.revision_id = i.revision_id WHERE r.kyp_id = $1) +
		(SELECT COUNT(*) FROM kyp_step_param p JOIN kyp_step s ON s.step_id = p.step_id JOIN kyp_revision r ON r.revision_id = s.revision_id WHERE r.kyp_id = $1)`,
		doc.ID).Scan(&orphans))
	assert.Equal(t, 3, orphans, "only LIZA's 3 inputs remain, no params")

	// Saving an empty content clears everything.
	_, err = repo.SaveDraft(ctx, doc.ID, 0, kyp.Content{}, "rnd2")
	require.NoError(t, err)
	got, err = repo.GetRevision(ctx, doc.ID, 0)
	require.NoError(t, err)
	assert.Empty(t, got.Materials)
	assert.Empty(t, got.Steps)
}

func TestKypDocumentRepository_SaveErrors(t *testing.T) {
	db := newKypDB(t, "kyp_document_errors")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	doc := saveFixture(t, repo, "STAGE", kypfixture.Stage())

	_, err := repo.SaveDraft(ctx, 999999, 0, kyp.Content{}, "x")
	assert.ErrorIs(t, err, kyp.ErrKypNotFound)
	_, err = repo.SaveDraft(ctx, doc.ID, 5, kyp.Content{}, "x")
	assert.ErrorIs(t, err, kyp.ErrRevisionNotFound)

	// Unknown master code -> ErrUnknownMasterCode, and the transaction rolls back.
	bad := kypfixture.Stage()
	require.NoError(t, bad.Normalize())
	bad.Steps[0].ProcessTypeCode = "NOPE"
	_, err = repo.SaveDraft(ctx, doc.ID, 0, bad, "x")
	assert.ErrorIs(t, err, kyp.ErrUnknownMasterCode)
	got, err := repo.GetRevision(ctx, doc.ID, 0)
	require.NoError(t, err)
	assert.NotContains(t, err2str(repo.SaveDraft(ctx, doc.ID, 0, bad, "x")), "fkey", "no constraint names to clients")
	assert.Len(t, got.Steps, 5, "failed save left the previous content")
	assert.Equal(t, "AUTOCLAVE", got.Steps[0].ProcessTypeCode)

	// A RELEASED revision is immutable (release itself is K005; set the state directly).
	_, err = db.ExecContext(ctx, `UPDATE kyp_revision SET status = 'RELEASED', released_at = NOW(), released_by = 'rnd'
		WHERE kyp_id = $1 AND rev_no = 0`, doc.ID)
	require.NoError(t, err)
	_, err = repo.SaveDraft(ctx, doc.ID, 0, kyp.Content{}, "x")
	assert.ErrorIs(t, err, kyp.ErrRevisionNotDraft)
}

func TestKypDocumentRepository_CreateListGet(t *testing.T) {
	db := newKypDB(t, "kyp_document_list")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	for _, name := range []string{"HELIOS-2", "STAGE", "BELMONT", "LIZA"} {
		saveFixture(t, repo, name, kypfixture.All()[name])
	}
	_, err := repo.Create(ctx, "helios-2", kyp.Header{}, "rnd")
	assert.ErrorIs(t, err, kyp.ErrKypNameExists, "names are unique case-insensitively")

	created, err := repo.Create(ctx, "NEW-1", kyp.Header{ClassificationCode: "DOPEDYED", CustomerCode: "C001",
		CustomerName: "SNAP", DevelopmentDate: "2026-12-18"}, "rnd")
	require.NoError(t, err)
	assert.Equal(t, int32(0), created.LatestRevNo)
	assert.Equal(t, kyp.StatusDraft, created.LatestStatus)
	assert.True(t, created.HasDraft)
	assert.Equal(t, int32(1), created.RevisionCount)
	assert.Equal(t, "Dopedyed", created.ClassificationName)
	assert.Equal(t, "2026-12-18", created.DevelopmentDate)

	_, err = repo.Create(ctx, "BAD-CLASS", kyp.Header{ClassificationCode: "NOPE"}, "rnd")
	assert.ErrorIs(t, err, kyp.ErrUnknownMasterCode)

	list := func(f kyp.DocumentFilter) []string {
		t.Helper()
		f.Normalize()
		items, total, err := repo.List(ctx, f)
		require.NoError(t, err)
		names := make([]string, 0, len(items))
		for _, d := range items {
			names = append(names, d.Name)
		}
		assert.Equal(t, int64(len(names)), total)
		sort.Strings(names)
		return names
	}
	assert.Len(t, list(kyp.DocumentFilter{PageSize: 100}), 5)
	assert.Equal(t, []string{"HELIOS-2"}, list(kyp.DocumentFilter{Search: "ttm 5400"}), "search by product description")
	assert.Equal(t, []string{"STAGE"}, list(kyp.DocumentFilter{Search: "sta"}), "search by name")
	assert.Equal(t, []string{"HELIOS-2", "NEW-1"}, list(kyp.DocumentFilter{ClassificationCode: "dopedyed"}))
	assert.Equal(t, []string{"BELMONT"}, list(kyp.DocumentFilter{Customer: "inte"}), "partial customer name")
	assert.Equal(t, []string{"NEW-1"}, list(kyp.DocumentFilter{Customer: "c001"}), "customer code")
	assert.Len(t, list(kyp.DocumentFilter{Status: kyp.StatusDraft}), 5)
	assert.Empty(t, list(kyp.DocumentFilter{Status: kyp.StatusReleased}))

	// Paging + sort by name.
	f := kyp.DocumentFilter{Page: 2, PageSize: 2, SortBy: "name", SortOrder: "asc"}
	f.Normalize()
	page, total, err := repo.List(ctx, f)
	require.NoError(t, err)
	assert.Equal(t, int64(5), total)
	require.Len(t, page, 2)
	assert.Equal(t, "LIZA", page[0].Name)
	assert.Equal(t, "NEW-1", page[1].Name)

	d, revs, err := repo.Get(ctx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, "NEW-1", d.Name)
	require.Len(t, revs, 1)
	assert.Equal(t, kyp.StatusDraft, revs[0].Status)
	assert.Nil(t, revs[0].ReleasedAt)

	_, _, err = repo.Get(ctx, 999999)
	assert.ErrorIs(t, err, kyp.ErrKypNotFound)
	_, err = repo.GetRevision(ctx, created.ID, 3)
	assert.ErrorIs(t, err, kyp.ErrRevisionNotFound)
}

// readyDraft creates a KYP whose DRAFT rev 0 holds the given fixture content.
func readyDraft(t *testing.T, repo *postgres.KypDocumentRepository, name string, c kyp.Content) *kyp.Document {
	t.Helper()
	return saveFixture(t, repo, name, c)
}

func statusCounts(t *testing.T, db *postgres.DB, kypID int64) map[string]int {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT status, COUNT(*) FROM kyp_revision WHERE kyp_id = $1 GROUP BY status`, kypID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		require.NoError(t, rows.Scan(&s, &n))
		out[s] = n
	}
	require.NoError(t, rows.Err())
	return out
}

func TestKypDocumentRepository_ReleaseLifecycle(t *testing.T) {
	db := newKypDB(t, "kyp_lifecycle")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	doc := readyDraft(t, repo, "HELIOS-2", kypfixture.Helios2())
	rel, err := repo.Release(ctx, doc.ID, 0, "rnd")
	require.NoError(t, err)
	assert.Equal(t, kyp.StatusReleased, rel.Status)
	assert.Equal(t, "rnd", rel.ReleasedBy)
	require.NotNil(t, rel.ReleasedAt)
	assert.Len(t, rel.Steps, len(kypfixture.Helios2().Steps))

	// RELEASED is immutable and cannot be released or deleted again.
	_, err = repo.SaveDraft(ctx, doc.ID, 0, kyp.Content{}, "rnd")
	assert.ErrorIs(t, err, kyp.ErrRevisionNotDraft)
	_, err = repo.Release(ctx, doc.ID, 0, "rnd")
	assert.ErrorIs(t, err, kyp.ErrRevisionNotDraft)
	_, err = repo.DeleteDraft(ctx, doc.ID, 0, "rnd")
	assert.ErrorIs(t, err, kyp.ErrRevisionNotDraft)
	_, err = repo.Release(ctx, doc.ID, 9, "rnd")
	assert.ErrorIs(t, err, kyp.ErrRevisionNotFound)
	_, err = repo.Release(ctx, 999999, 0, "rnd")
	assert.ErrorIs(t, err, kyp.ErrKypNotFound)

	// New revision: copy of the RELEASED one, as DRAFT rev 1; a second one is refused.
	rev1, err := repo.CreateRevision(ctx, doc.ID, "rnd2")
	require.NoError(t, err)
	assert.Equal(t, int32(1), rev1.RevNo)
	assert.Equal(t, kyp.StatusDraft, rev1.Status)
	assert.Nil(t, rev1.ReleasedAt)
	assert.Empty(t, rev1.ReleasedBy)
	assert.Equal(t, rel.Notes, rev1.Notes)
	assert.Equal(t, rel.Header, rev1.Header)
	assert.Equal(t, rel.Packing, rev1.Packing)
	require.Len(t, rev1.Steps, len(rel.Steps))
	for i, s := range rev1.Steps {
		w := rel.Steps[i]
		assert.Equal(t, w.Label, s.Label)
		assert.Equal(t, w.Inputs, s.Inputs)
		assert.Equal(t, w.Machines, s.Machines)
		assert.Equal(t, w.Params, s.Params)
		assert.Equal(t, w.TPM, s.TPM)
		assert.NotEqual(t, w.ID, s.ID, "a copy has its own rows")
	}
	require.Len(t, rev1.Materials, len(rel.Materials))
	assert.NoError(t, kyp.ValidateGraph(rev1.Materials, rev1.Steps))
	_, err = repo.CreateRevision(ctx, doc.ID, "rnd2")
	assert.ErrorIs(t, err, kyp.ErrDraftExists)

	// Editing the draft does not touch the RELEASED revision.
	small := kypfixture.Liza()
	require.NoError(t, small.Normalize())
	_, err = repo.SaveDraft(ctx, doc.ID, 1, small, "rnd2")
	require.NoError(t, err)
	still, err := repo.GetRevision(ctx, doc.ID, 0)
	require.NoError(t, err)
	assert.Len(t, still.Steps, len(rel.Steps))

	// Release rev 1: rev 0 becomes SUPERSEDED, one RELEASED remains.
	rel1, err := repo.Release(ctx, doc.ID, 1, "rnd3")
	require.NoError(t, err)
	assert.Equal(t, "rnd3", rel1.ReleasedBy)
	assert.Equal(t, map[string]int{"RELEASED": 1, "SUPERSEDED": 1}, statusCounts(t, db, doc.ID))
	old, err := repo.GetRevision(ctx, doc.ID, 0)
	require.NoError(t, err)
	assert.Equal(t, kyp.StatusSuperseded, old.Status)
	assert.Equal(t, "rnd", old.ReleasedBy, "the supersede keeps the original release stamp")
	require.NotNil(t, old.ReleasedAt)

	// The next revision copies the newest RELEASED (rev 1, LIZA content), not the SUPERSEDED one.
	rev2, err := repo.CreateRevision(ctx, doc.ID, "rnd")
	require.NoError(t, err)
	assert.Equal(t, int32(2), rev2.RevNo)
	assert.Len(t, rev2.Steps, 3)

	// Deleting the draft keeps the head and the released history.
	gone, err := repo.DeleteDraft(ctx, doc.ID, 2, "rnd")
	require.NoError(t, err)
	assert.False(t, gone)
	d, revs, err := repo.Get(ctx, doc.ID)
	require.NoError(t, err)
	assert.Equal(t, "HELIOS-2", d.Name)
	assert.Len(t, revs, 2)
	assert.False(t, d.HasDraft)
	_, err = repo.GetRevision(ctx, doc.ID, 2)
	assert.ErrorIs(t, err, kyp.ErrRevisionNotFound)
	var orphans int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM kyp_step s LEFT JOIN kyp_revision r ON r.revision_id = s.revision_id WHERE r.revision_id IS NULL)`).Scan(&orphans))
	assert.Zero(t, orphans)
	// rev_no is not reused by a deleted draft's neighbour: the next one is MAX+1 = 2 again (no gap risk).
	rev2b, err := repo.CreateRevision(ctx, doc.ID, "rnd")
	require.NoError(t, err)
	assert.Equal(t, int32(2), rev2b.RevNo)
}

func TestKypDocumentRepository_ReleaseRejections(t *testing.T) {
	db := newKypDB(t, "kyp_release_reject")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	// An empty draft is valid to save, not to release (K004 review).
	empty, err := repo.Create(ctx, "EMPTY", kyp.Header{}, "rnd")
	require.NoError(t, err)
	_, err = repo.Release(ctx, empty.ID, 0, "rnd")
	assert.ErrorIs(t, err, kyp.ErrEmptyRevision)
	assert.Equal(t, map[string]int{"DRAFT": 1}, statusCounts(t, db, empty.ID))

	// A graph that became invalid in the database (service validation bypassed) is refused.
	doc := readyDraft(t, repo, "STAGE", kypfixture.Stage())
	_, err = db.ExecContext(ctx, `DELETE FROM kyp_step_input WHERE step_id = (
		SELECT s.step_id FROM kyp_step s JOIN kyp_revision r ON r.revision_id = s.revision_id
		WHERE r.kyp_id = $1 AND s.label = 'C') AND source_step_id IS NOT NULL`, doc.ID)
	require.NoError(t, err)
	_, err = repo.Release(ctx, doc.ID, 0, "rnd")
	assert.ErrorIs(t, err, kyp.ErrNotOneFinalStep)
	assert.Equal(t, map[string]int{"DRAFT": 1}, statusCounts(t, db, doc.ID), "a refused release changes nothing")

	// CreateRevision with no RELEASED revision (only a DRAFT exists) is refused as a draft conflict.
	_, err = repo.CreateRevision(ctx, doc.ID, "rnd")
	assert.ErrorIs(t, err, kyp.ErrDraftExists)
	_, err = repo.CreateRevision(ctx, 999999, "rnd")
	assert.ErrorIs(t, err, kyp.ErrKypNotFound)
}

func TestKypDocumentRepository_Duplicate(t *testing.T) {
	db := newKypDB(t, "kyp_duplicate")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	src := readyDraft(t, repo, "HELIOS-1", kypfixture.Helios2())
	// Only a DRAFT exists: fallback to the newest revision.
	d, err := repo.Duplicate(ctx, src.ID, nil, "HELIOS-2", "dari HELIOS-1", "rnd")
	require.NoError(t, err)
	assert.Equal(t, "HELIOS-2", d.Name)
	assert.Equal(t, src.ID, d.DuplicatedFromID)
	assert.Equal(t, "HELIOS-1", d.DuplicatedFromName)
	assert.Equal(t, "dari HELIOS-1", d.DuplicateNote)
	assert.Equal(t, int32(0), d.LatestRevNo)
	assert.Equal(t, kyp.StatusDraft, d.LatestStatus)
	assert.Equal(t, int32(1), d.RevisionCount)
	copied, err := repo.GetRevision(ctx, d.ID, 0)
	require.NoError(t, err)
	assert.Equal(t, "HELIOS-2", copied.KypName)
	assert.Len(t, copied.Steps, len(kypfixture.Helios2().Steps))
	assert.NoError(t, kyp.ValidateGraph(copied.Materials, copied.Steps))

	// Name uniqueness is case-insensitive; a missing source or revision is reported.
	_, err = repo.Duplicate(ctx, src.ID, nil, "helios-2", "", "rnd")
	assert.ErrorIs(t, err, kyp.ErrKypNameExists)
	_, err = repo.Duplicate(ctx, 999999, nil, "NOPE", "", "rnd")
	assert.ErrorIs(t, err, kyp.ErrKypNotFound)
	nine := int32(9)
	_, err = repo.Duplicate(ctx, src.ID, &nine, "NOPE", "", "rnd")
	assert.ErrorIs(t, err, kyp.ErrRevisionNotFound)
	var heads int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM kyp_head`).Scan(&heads))
	assert.Equal(t, 2, heads, "failed duplicates leave no head behind")

	// Default source = newest RELEASED, even when a newer DRAFT exists; explicit rev_no 0 picks the old one.
	_, err = repo.Release(ctx, src.ID, 0, "rnd")
	require.NoError(t, err)
	_, err = repo.CreateRevision(ctx, src.ID, "rnd")
	require.NoError(t, err)
	small := kypfixture.Liza()
	require.NoError(t, small.Normalize())
	_, err = repo.SaveDraft(ctx, src.ID, 1, small, "rnd")
	require.NoError(t, err)
	d2, err := repo.Duplicate(ctx, src.ID, nil, "FROM-RELEASED", "", "rnd")
	require.NoError(t, err)
	assert.Empty(t, d2.DuplicateNote)
	r2, err := repo.GetRevision(ctx, d2.ID, 0)
	require.NoError(t, err)
	assert.Len(t, r2.Steps, len(kypfixture.Helios2().Steps), "copied the RELEASED rev 0, not the newer LIZA draft")
	one := int32(1)
	d3, err := repo.Duplicate(ctx, src.ID, &one, "FROM-DRAFT", "x", "rnd")
	require.NoError(t, err)
	r3, err := repo.GetRevision(ctx, d3.ID, 0)
	require.NoError(t, err)
	assert.Len(t, r3.Steps, 3, "explicit revision 1 = the LIZA draft")
	assert.Equal(t, kyp.StatusDraft, r3.Status, "a copy always starts as DRAFT")

	// The source may be deleted later: the copy keeps existing and its origin is cleared (ON DELETE SET NULL).
	_, err = db.ExecContext(ctx, `DELETE FROM kyp_head WHERE kyp_id = $1`, src.ID)
	require.NoError(t, err)
	got, _, err := repo.Get(ctx, d.ID)
	require.NoError(t, err)
	assert.Zero(t, got.DuplicatedFromID)
}

func TestKypDocumentRepository_DeleteDraft(t *testing.T) {
	db := newKypDB(t, "kyp_delete_draft")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	// Sole DRAFT: the head goes with it, with all content.
	solo := readyDraft(t, repo, "SOLO", kypfixture.Belmont())
	gone, err := repo.DeleteDraft(ctx, solo.ID, 0, "rnd")
	require.NoError(t, err)
	assert.True(t, gone)
	_, _, err = repo.Get(ctx, solo.ID)
	assert.ErrorIs(t, err, kyp.ErrKypNotFound)
	var rows int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM kyp_revision) + (SELECT COUNT(*) FROM kyp_step) + (SELECT COUNT(*) FROM kyp_material)`).Scan(&rows))
	assert.Zero(t, rows)
	_, err = repo.DeleteDraft(ctx, solo.ID, 0, "rnd")
	assert.ErrorIs(t, err, kyp.ErrKypNotFound)

	// DRAFT next to a RELEASED revision: only the draft goes, the head survives.
	doc := readyDraft(t, repo, "KEEP", kypfixture.Liza())
	_, err = repo.Release(ctx, doc.ID, 0, "rnd")
	require.NoError(t, err)
	_, err = repo.CreateRevision(ctx, doc.ID, "rnd")
	require.NoError(t, err)
	gone, err = repo.DeleteDraft(ctx, doc.ID, 1, "rnd")
	require.NoError(t, err)
	assert.False(t, gone)
	assert.Equal(t, map[string]int{"RELEASED": 1}, statusCounts(t, db, doc.ID))
	_, err = repo.DeleteDraft(ctx, doc.ID, 5, "rnd")
	assert.ErrorIs(t, err, kyp.ErrRevisionNotFound)

	// A head whose only revision is SUPERSEDED/RELEASED can never be deleted through DeleteDraft,
	// and a draft left next to a SUPERSEDED-only history keeps the head.
	_, err = repo.CreateRevision(ctx, doc.ID, "rnd")
	require.NoError(t, err)
	_, err = repo.Release(ctx, doc.ID, 1, "rnd")
	require.NoError(t, err)
	_, err = repo.DeleteDraft(ctx, doc.ID, 0, "rnd")
	assert.ErrorIs(t, err, kyp.ErrRevisionNotDraft, "rev 0 is SUPERSEDED")
	_, err = repo.DeleteDraft(ctx, doc.ID, 1, "rnd")
	assert.ErrorIs(t, err, kyp.ErrRevisionNotDraft, "rev 1 is RELEASED")
	_, _, err = repo.Get(ctx, doc.ID)
	assert.NoError(t, err, "the head with released history is never hard-deleted")
}

// raceTimes runs fn n times at once, released together by a barrier, and returns the errors.
func raceTimes(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = fn(i)
		}()
	}
	close(start)
	wg.Wait()
	return errs
}

func TestKypDocumentRepository_Race_ConcurrentRelease(t *testing.T) {
	db := newKypDB(t, "kyp_race_release")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	for round := range 3 {
		doc := readyDraft(t, repo, "RACE-REL-"+string(rune('A'+round)), kypfixture.Helios2())
		errs := raceTimes(6, func(int) error { _, err := repo.Release(ctx, doc.ID, 0, "rnd"); return err })
		ok := 0
		for _, err := range errs {
			if err == nil {
				ok++
				continue
			}
			assert.ErrorIs(t, err, kyp.ErrRevisionNotDraft, "losers see the revision already released")
		}
		assert.Equal(t, 1, ok, "exactly one release wins")
		assert.Equal(t, map[string]int{"RELEASED": 1}, statusCounts(t, db, doc.ID))
	}

	// Two different drafts of one KYP can never both be released: there is only ever one DRAFT.
	doc := readyDraft(t, repo, "RACE-REL-NEXT", kypfixture.Stage())
	_, err := repo.Release(ctx, doc.ID, 0, "rnd")
	require.NoError(t, err)
	_, err = repo.CreateRevision(ctx, doc.ID, "rnd")
	require.NoError(t, err)
	errs := raceTimes(6, func(int) error { _, err := repo.Release(ctx, doc.ID, 1, "rnd"); return err })
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	assert.Equal(t, 1, ok)
	assert.Equal(t, map[string]int{"RELEASED": 1, "SUPERSEDED": 1}, statusCounts(t, db, doc.ID))
}

func TestKypDocumentRepository_Race_ConcurrentCreateRevision(t *testing.T) {
	db := newKypDB(t, "kyp_race_newrev")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	doc := readyDraft(t, repo, "RACE-NEW", kypfixture.Helios2())
	_, err := repo.Release(ctx, doc.ID, 0, "rnd")
	require.NoError(t, err)

	errs := raceTimes(8, func(int) error { _, err := repo.CreateRevision(ctx, doc.ID, "rnd"); return err })
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
			continue
		}
		assert.ErrorIs(t, err, kyp.ErrDraftExists, "losers are told a draft exists, not a constraint name")
	}
	assert.Equal(t, 1, ok, "exactly one new draft")
	assert.Equal(t, map[string]int{"RELEASED": 1, "DRAFT": 1}, statusCounts(t, db, doc.ID))
}

func TestKypDocumentRepository_Race_ReleaseVsSaveVsDelete(t *testing.T) {
	db := newKypDB(t, "kyp_race_mixed")
	seedKypFixtureMasters(t, db)
	repo := postgres.NewKypDocumentRepository(db)
	ctx := context.Background()

	// Release, save and delete of the same draft at once: whatever order wins, the result is consistent
	// (released content complete, or draft gone) and nothing returns an unmapped error.
	doc := readyDraft(t, repo, "RACE-MIX", kypfixture.Helios2())
	small := kypfixture.Liza()
	require.NoError(t, small.Normalize())
	errs := raceTimes(6, func(i int) error {
		switch i % 3 {
		case 0:
			_, err := repo.Release(ctx, doc.ID, 0, "rnd")
			return err
		case 1:
			_, err := repo.SaveDraft(ctx, doc.ID, 0, small, "rnd")
			return err
		default:
			_, err := repo.DeleteDraft(ctx, doc.ID, 0, "rnd")
			return err
		}
	})
	for _, err := range errs {
		if err == nil {
			continue
		}
		assert.True(t, errors.Is(err, kyp.ErrRevisionNotDraft) || errors.Is(err, kyp.ErrKypNotFound) || errors.Is(err, kyp.ErrRevisionNotFound),
			"unexpected error: %v", err)
	}
	counts := statusCounts(t, db, doc.ID)
	assert.LessOrEqual(t, counts["RELEASED"], 1)
	assert.LessOrEqual(t, counts["DRAFT"], 1)
	if counts["RELEASED"] == 1 {
		rev, err := repo.GetRevision(ctx, doc.ID, 0)
		require.NoError(t, err)
		assert.NoError(t, kyp.ValidateGraph(rev.Materials, rev.Steps), "a released revision is always a complete graph")
		assert.NotEmpty(t, rev.Steps)
	}
}
