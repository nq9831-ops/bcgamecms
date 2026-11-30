package responsible

import "context"

// AdminStatus returns the operator snapshot of a player's responsible-gambling
// state for one currency. It reuses the player Status read; help resources fall
// back to the default region because the admin API does not resolve the
// player's country.
func (s *Service) AdminStatus(ctx context.Context, tenantID, userID, currency string) (Status, error) {
	return s.Status(ctx, tenantID, userID, currency, "")
}
