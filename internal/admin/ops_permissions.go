package admin

import "net/http"

// OpsPermissionAlternates lists additional permission codes that may satisfy a
// route whose primary code is being migrated to the W0 operations dictionary.
// The primary code from routePermission keeps working, so existing admin roles
// never lose access; a role holding any alternate is also admitted. This is the
// "extend, never replace" rule the W0 merge review required for the two
// collided GET routes (bets: reports.view→bob.view, tickets: tickets.view→cs.view).
//
// Only routes that already have handlers and a pre-existing permission are
// listed. The remaining OpsRoutePermissions entries become active when their
// W55–W65 handlers land; until then they have no route to guard.
func OpsPermissionAlternates(r *http.Request) []string {
	if r.Method != http.MethodGet {
		return nil
	}
	segments := adminRouteSegments(r.URL.EscapedPath())
	if len(segments) != 1 {
		return nil
	}
	switch segments[0] {
	case "bets":
		return []string{"bob.view"}
	case "tickets":
		return []string{"cs.view"}
	}
	return nil
}

// OpsPermissionCodes lists the permission seeds added by 007_ops_permissions.sql.
func OpsPermissionCodes() []string {
	return []string{
		"bob.view", "bob.operate", "bob.approve", "bob.review", "bob.audit",
		"cms.view", "cms.manage", "cms.review",
		"cs.view", "cs.operate", "cs.supervise", "cs.dispute",
		"reports.export", "export.approve",
	}
}

// OpsRoutePermissions is the wiring proposal for routePermission. The main
// controller merges it into authorize.go; windows must not edit that file.
func OpsRoutePermissions() map[string]string {
	return map[string]string{
		"GET /v1/admin/bets":                            "bob.view",
		"GET /v1/admin/bets/{id}":                       "bob.view",
		"GET /v1/admin/bet-exceptions":                  "bob.view",
		"POST /v1/admin/bet-exceptions/{id}/claim":      "bob.operate",
		"POST /v1/admin/bet-exceptions/{id}/resolve":    "bob.operate",
		"POST /v1/admin/bets/supplement":                "bob.operate",
		"POST /v1/admin/bets/{id}/cancel":               "bob.operate",
		"POST /v1/admin/bets/{id}/void":                 "bob.operate",
		"POST /v1/admin/bets/{id}/recalc":               "bob.operate",
		"POST /v1/admin/bet-adjustments/{id}/approve":   "bob.approve",
		"POST /v1/admin/bet-adjustments/{id}/review":    "bob.review",
		"GET /v1/admin/content":                         "cms.view",
		"POST /v1/admin/content":                        "cms.manage",
		"POST /v1/admin/content/{id}/publish":           "cms.review",
		"POST /v1/admin/content/{id}/offline":           "cms.manage",
		"POST /v1/admin/content/{id}/rollback":          "cms.manage",
		"POST /v1/admin/media":                          "cms.manage",
		"GET /v1/admin/legal":                           "cms.view",
		"POST /v1/admin/legal":                          "cms.manage",
		"GET /v1/admin/tickets":                         "cs.view",
		"POST /v1/admin/tickets/{id}/assign":            "cs.supervise",
		"POST /v1/admin/tickets/{id}/escalate":          "cs.supervise",
		"POST /v1/admin/tickets/{id}/resolve":           "cs.operate",
		"GET /v1/admin/support/sessions":                "cs.view",
		"POST /v1/admin/support/sessions/{id}/transfer": "cs.supervise",
		"GET /v1/admin/disputes":                        "cs.dispute",
		"POST /v1/admin/disputes/{id}/decide":           "cs.dispute",
		"POST /v1/admin/reports/{code}/export":          "reports.export",
		"GET /v1/admin/data-quality":                    "reports.view",
		"GET /v1/admin/export-jobs":                     "export.approve",
		"POST /v1/admin/export-jobs/{id}/approve":       "export.approve",
	}
}
