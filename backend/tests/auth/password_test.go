package auth_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"sre-platform/backend/internal/auth"
)

func TestValidatePassword_Limits(t *testing.T) {
	cases := []struct {
		name string
		pw   string
		ok   bool
	}{
		{"empty", "", false},
		{"nine bytes", strings.Repeat("a", 9), false},
		{"ten bytes", strings.Repeat("a", 10), true},
		{"72 bytes", strings.Repeat("a", 72), true},
		// bcrypt silently ignores everything past byte 72, so a longer
		// password would accept any suffix: reject rather than truncate.
		{"73 bytes", strings.Repeat("a", 73), false},
		// 24 three-byte runes = 72 bytes but only 24 characters: the limit is bytes.
		{"72 bytes multibyte", strings.Repeat("€", 24), true},
		{"75 bytes multibyte", strings.Repeat("€", 25), false},
		{"whitespace only", strings.Repeat(" \t", 8), false},
		{"inner spaces fine", "correct horse battery", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := auth.ValidatePassword(tc.pw)
			if tc.ok && err != nil {
				t.Fatalf("want valid, got %v", err)
			}
			if !tc.ok && !errors.Is(err, auth.ErrWeakPassword) {
				t.Fatalf("want ErrWeakPassword, got %v", err)
			}
		})
	}
}

func TestHasher_HashAndVerify(t *testing.T) {
	h := auth.NewHasher(bcrypt.MinCost)
	hash, err := h.Hash("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if hash == "correct horse battery" || !strings.HasPrefix(hash, "$2") {
		t.Fatalf("hash does not look like bcrypt: %q", hash)
	}
	if cost, _ := bcrypt.Cost([]byte(hash)); cost != bcrypt.MinCost {
		t.Fatalf("cost = %d, want %d", cost, bcrypt.MinCost)
	}
	if !h.Verify(hash, "correct horse battery") {
		t.Fatal("right password rejected")
	}
	if h.Verify(hash, "correct horse batterY") {
		t.Fatal("wrong password accepted")
	}
	if h.Verify("not-a-hash", "correct horse battery") {
		t.Fatal("garbage hash accepted")
	}
	if h.Verify("", "") {
		t.Fatal("empty hash (OAuth-only user) accepted")
	}
}

func TestHasher_DefaultCostIs12(t *testing.T) {
	if auth.DefaultCost != 12 {
		t.Fatalf("DefaultCost = %d", auth.DefaultCost)
	}
	hash, err := auth.NewHasher(0).Hash("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if cost, _ := bcrypt.Cost([]byte(hash)); cost != 12 {
		t.Fatalf("zero cost should fall back to 12, got %d", cost)
	}
}

// VerifyDummy must cost about as much as a real compare, otherwise the
// response time of login tells an attacker which emails have accounts.
func TestHasher_VerifyDummyBurnsComparableTime(t *testing.T) {
	const cost = 10 // high enough that bcrypt dominates timer noise
	h := auth.NewHasher(cost)
	hash, err := h.Hash("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	measure := func(f func()) time.Duration {
		best := time.Duration(1<<63 - 1)
		for range 3 {
			start := time.Now()
			f()
			if d := time.Since(start); d < best {
				best = d
			}
		}
		return best
	}
	genuine := measure(func() { h.Verify(hash, "wrong password here") })
	dummy := measure(func() { h.VerifyDummy("wrong password here") })
	if dummy < genuine/3 {
		t.Fatalf("dummy compare took %v, real compare %v: timing reveals unknown accounts", dummy, genuine)
	}
}
