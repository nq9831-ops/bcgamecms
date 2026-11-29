package gateway

import (
	"net/http"

	"bcgame/internal/tablegame"
)

// RegisterDragonTiger installs the dragon-tiger route family using the shared
// tablegame engine and W43 draw vault. Privileged routes use the same admin
// namespace as baccarat.
func RegisterDragonTiger(mux *http.ServeMux, deps TableGameDependencies) {
	registerTableGameFamily(mux, deps, tablegame.GameDragonTiger, "/v1/dragon-tiger")
}
