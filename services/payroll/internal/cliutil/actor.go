package cliutil

import (
	"context"
	"fmt"
	"strings"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// ResolveActor turns the free-text -actor of an admin CLI into a verified identity (T247). The actor must be a user_id that
// exists in pyr_user_scope (the IAM user_id the API also uses) and hold a scope on company:division; its scopes come from the
// table, not from the command line. The match is exact after trimming: another spelling ("Alice" for "alice") is an unknown
// user, so one person cannot approve their own proposal under a second name, which the DB 4-eyes check (case-insensitive on
// the stored actor) would otherwise only catch when the two names differ by case or spaces alone.
func ResolveActor(ctx context.Context, r scope.Resolver, actor string, company int16, division string) (scope.Identity, error) {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return scope.Identity{}, apperr.New(apperr.CodeValidation, "-actor wajib", map[string]string{"field": "actor"})
	}
	scopes, err := r.Resolve(ctx, actor)
	if err != nil {
		return scope.Identity{}, fmt.Errorf("resolve actor %q: %w", actor, err)
	}
	if len(scopes) == 0 {
		return scope.Identity{}, apperr.New(apperr.CodePermissionDenied,
			fmt.Sprintf("aktor %q tidak dikenal: harus user_id yang terdaftar di pyr_user_scope (persis sama, termasuk huruf besar/kecil)", actor),
			map[string]string{"actor": actor})
	}
	for _, s := range scopes {
		if s.CompanyID() == company && s.Division() == division {
			return scope.Identity{UserID: actor, Scopes: scopes}, nil
		}
	}
	return scope.Identity{}, apperr.DivisionForbidden(company, division)
}
