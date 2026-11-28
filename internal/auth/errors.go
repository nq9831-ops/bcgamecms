package auth

import (
	"errors"
	"regexp"
)

var (
	ErrUsernameTaken      = errors.New("auth: username taken")
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	ErrAccountLocked      = errors.New("auth: account locked")
)

var usernameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,19}$`)

// ValidateUsername enforces AUTH-003: 4-20 chars, [A-Za-z0-9_], first char a letter.
func ValidateUsername(username string) error {
	if !usernameRe.MatchString(username) {
		return errors.New("auth: username must be 4-20 chars, start with a letter, use [A-Za-z0-9_]")
	}
	return nil
}
