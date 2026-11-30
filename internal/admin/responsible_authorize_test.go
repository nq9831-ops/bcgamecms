package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRoutePermissionResponsible(t *testing.T) {
	cases := []struct{ method, path, want string }{
		{http.MethodGet, "/v1/admin/rg/users/u1", "rg.view"},
		{http.MethodPost, "/v1/admin/rg/users/u1/limits", "rg.manage"},
		{http.MethodPost, "/v1/admin/rg/users/u1/cooling-off", "rg.manage"},
		{http.MethodGet, "/v1/admin/rg/users/u1/limits", ""},
		{http.MethodPost, "/v1/admin/rg/users/u1", ""},
		{http.MethodPost, "/v1/admin/rg/users/u1/unknown", ""},
		{http.MethodGet, "/v1/admin/rg/users/", ""},
		{http.MethodPost, "/v1/admin/rg/users//limits", ""},
		{http.MethodDelete, "/v1/admin/rg/users/u1", ""},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		if got := routePermission(r); got != c.want {
			t.Fatalf("%s %s = %q, want %q", c.method, c.path, got, c.want)
		}
	}
}
