package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"sre-platform/backend/internal/store"
)

// Must match firstAdminLockKey in internal/store/postgres_auth.go (unexported).
const firstAdminLockKey int64 = 0x5a67_0004_0001

// CreateFirstAdmin promises ErrSetupClosed if ANY user exists. A plain
// CreateUser racing it can commit between the admin's NOT EXISTS check and its
// insert, so both would succeed. The two therefore share one advisory lock:
// exclusive for CreateFirstAdmin, shared for CreateUser.
//
// The interleaving itself cannot be forced from outside, so this holds the
// lock the way an in-flight call would and asserts the other side waits.
// Without the lock a call returns at once and the test fails; with it, no
// timing assumption can make a correct store fail.
func TestPostgresStore_SignupsSerialiseOnTheFirstAdminLock(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	const settle = 400 * time.Millisecond // how long a call must stay blocked

	// holdLock takes the advisory lock in a transaction of its own and returns
	// the function that releases it.
	holdLock := func(t *testing.T, fn string) (release func()) {
		t.Helper()
		tx, err := pgHarness.pool.Begin(ctx)
		noErr(t, err)
		if _, err := tx.Exec(ctx, `SELECT `+fn+`($1)`, firstAdminLockKey); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: %v", fn, err)
		}
		// Registered as cleanup too: a failed assertion must not leave the
		// connection checked out, or closing the pool at exit would hang.
		var once sync.Once
		release = func() { once.Do(func() { noErr(t, tx.Rollback(ctx)) }) }
		t.Cleanup(release)
		return release
	}
	assertBlocked := func(t *testing.T, done <-chan error, what string) {
		t.Helper()
		select {
		case err := <-done:
			t.Fatalf("%s returned (%v) while the conflicting lock was held; it must wait", what, err)
		case <-time.After(settle):
		}
	}
	assertDone := func(t *testing.T, done <-chan error, what string) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatalf("%s did not finish after the lock was released", what)
			return nil
		}
	}

	t.Run("CreateUser waits for an in-flight CreateFirstAdmin", func(t *testing.T) {
		s := pgHarness.freshStore(t, dsn)
		release := holdLock(t, "pg_advisory_xact_lock")
		done := make(chan error, 1)
		go func() {
			_, err := s.CreateUser(ctx, "viewer@example.com", "h", "Vee", "viewer")
			done <- err
		}()
		assertBlocked(t, done, "CreateUser")
		release()
		noErr(t, assertDone(t, done, "CreateUser"))
	})

	t.Run("CreateFirstAdmin waits for an in-flight CreateUser", func(t *testing.T) {
		s := pgHarness.freshStore(t, dsn)
		release := holdLock(t, "pg_advisory_xact_lock_shared")
		done := make(chan error, 1)
		go func() {
			_, err := s.CreateFirstAdmin(ctx, "admin@example.com", "h", "Ada")
			done <- err
		}()
		assertBlocked(t, done, "CreateFirstAdmin")
		release()
		noErr(t, assertDone(t, done, "CreateFirstAdmin"))
	})

	t.Run("a user that committed while CreateFirstAdmin waited closes setup", func(t *testing.T) {
		s := pgHarness.freshStore(t, dsn)
		// An in-flight CreateUser holds the shared lock, inserts and commits...
		release := holdLock(t, "pg_advisory_xact_lock_shared")
		done := make(chan error, 1)
		go func() {
			_, err := s.CreateFirstAdmin(ctx, "admin@example.com", "h", "Ada")
			done <- err
		}()
		assertBlocked(t, done, "CreateFirstAdmin")
		_, err := pgHarness.pool.Exec(ctx,
			`INSERT INTO users (email, display_name, role) VALUES ('early@example.com', 'Early', 'viewer')`)
		noErr(t, err)
		release()
		// ...so the waiting CreateFirstAdmin must see that user and refuse.
		if err := assertDone(t, done, "CreateFirstAdmin"); !errors.Is(err, store.ErrSetupClosed) {
			t.Fatalf("CreateFirstAdmin after a user committed = %v, want ErrSetupClosed", err)
		}
	})

	t.Run("two CreateUser calls do not block each other", func(t *testing.T) {
		s := pgHarness.freshStore(t, dsn)
		release := holdLock(t, "pg_advisory_xact_lock_shared")
		defer release()
		done := make(chan error, 1)
		go func() {
			_, err := s.CreateUser(ctx, "second@example.com", "h", "Two", "viewer")
			done <- err
		}()
		noErr(t, assertDone(t, done, "CreateUser (shared lock held elsewhere)"))
	})
}
