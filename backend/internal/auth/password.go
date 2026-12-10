// Package auth holds the building blocks of email + password sign-in:
// password hashing, server-side sessions, rate limiting and the HTTP
// middleware that enforces sessions, roles and CSRF rules.
package auth

import (
	"crypto/rand"
	"errors"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

const (
	DefaultCost = 12
	// MaxPasswordBytes is bcrypt's input limit. bcrypt silently ignores
	// everything past it, so longer passwords are rejected rather than
	// truncated (otherwise any suffix would verify).
	MaxPasswordBytes = 72
	MinPasswordBytes = 10
)

// ErrWeakPassword wraps every password-policy failure; the message says which rule.
var ErrWeakPassword = errors.New("weak password")

// ValidatePassword enforces the policy on BYTES, not characters, because
// the bcrypt limit is in bytes.
func ValidatePassword(pw string) error {
	switch {
	case len(pw) < MinPasswordBytes:
		return weak("Use at least 10 characters.")
	case len(pw) > MaxPasswordBytes:
		return weak("Use at most 72 bytes; non-English characters count as 2 to 4 bytes each.")
	case strings.TrimSpace(pw) == "":
		return weak("A password cannot be only spaces.")
	}
	return nil
}

type policyError struct{ msg string }

func (e policyError) Error() string        { return e.msg }
func (e policyError) Is(target error) bool { return target == ErrWeakPassword }

func weak(msg string) error { return policyError{msg} }

type Hasher struct {
	cost int
	// dummy is a real hash of a random password at the same cost, so
	// VerifyDummy does exactly the work of a genuine failed compare.
	dummy []byte
}

// NewHasher returns a bcrypt hasher; cost outside bcrypt's range falls back
// to DefaultCost (tests pass bcrypt.MinCost to stay fast).
func NewHasher(cost int) *Hasher {
	if cost < bcrypt.MinCost || cost > bcrypt.MaxCost {
		cost = DefaultCost
	}
	pw := make([]byte, 32)
	if _, err := rand.Read(pw); err != nil {
		panic("auth: no randomness for dummy hash: " + err.Error())
	}
	dummy, err := bcrypt.GenerateFromPassword(pw, cost)
	if err != nil {
		panic("auth: dummy hash: " + err.Error())
	}
	return &Hasher{cost: cost, dummy: dummy}
}

func (h *Hasher) Hash(pw string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(pw), h.cost)
	return string(b), err
}

// Verify reports whether pw matches hash. An empty or malformed hash (an
// OAuth-only user) never matches.
func (h *Hasher) Verify(hash, pw string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

// VerifyDummy burns the time of a real compare. Call it when the email is
// unknown or the user is disabled so response time does not reveal which
// accounts exist.
func (h *Hasher) VerifyDummy(pw string) {
	_ = bcrypt.CompareHashAndPassword(h.dummy, []byte(pw))
}
