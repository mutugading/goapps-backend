package distribution

import (
	"reflect"
	"testing"
)

// classify is the single source of truth of Create and Precheck: the same rows give the same counts and lists whatever the
// caller does with the verdict (the DB-backed equality with Create is in tests/e2e/distribution_precheck_api_test.go).
func TestClassifyCounts(t *testing.T) {
	// A nil SlipSource cannot be used (HasBirthDate), so only the no-email branch, which short-circuits first, runs here.
	var res CreateResult
	st, why := classify(nil, empRow{id: 1, email: ""}, "N1", map[string]int{}, CreateOptions{}, &res)
	if st != StNoEmail || why != "" || res.NoEmail != 1 || !reflect.DeepEqual(res.NoEmailNIK, []string{"N1"}) || res.Queued != 0 {
		t.Fatalf("no email: %s %q %+v", st, why, res)
	}
}

func TestPrecheckAuditActionName(t *testing.T) {
	if auditPrecheck != "DISTRIBUTION_PRECHECK" {
		t.Fatal(auditPrecheck)
	}
}
