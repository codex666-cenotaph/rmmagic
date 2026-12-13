package api

import (
	"net/http"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
)

// requireTenantWide refuses the request with 403 unless the principal
// holds perm at tenant scope, and reports whether the handler may go on.
//
// dispatch admits a request when the permission is held at ANY scope, and
// the assistant bridge (executeInternal) skips dispatch altogether, so a
// handler that changes a tenant-wide resource (scripts, policies,
// notification channels, deployment rules, settings ...) must run this
// check itself: such a resource has no customer or site of its own, and a
// change to it reaches every customer's devices. A role held only at one
// customer or site must not be enough.
//
// It is the same decision as requireInTx(ctx, tx, perm, auth.TenantScope()):
// auth.Require lets only a tenant grant satisfy a tenant target, because no
// customer or site scope contains the tenant. Running it on the principal,
// before the transaction, answers 403 without touching the database. 403
// (not 404) is right here: the resource is one the caller can list, so the
// answer reveals nothing.
func requireTenantWide(w http.ResponseWriter, r *http.Request, perm auth.Permission) bool {
	p, _ := auth.PrincipalFrom(r.Context())
	if p == nil || !p.HasTenantWide(perm) {
		writeError(w, http.StatusForbidden,
			"this applies to the whole organization: it needs "+string(perm)+" for the whole organization, not only for a customer or site")
		return false
	}
	return true
}
