package store

import (
	"bytes"
	"context"
	"strings"
	"time"
)

type memSession struct {
	tokenHash                        []byte
	userID                           string
	createdAt, lastSeenAt, expiresAt time.Time
}

func oauthKey(provider, subject string) string { return provider + "\x00" + subject }

func copyUser(u User) User {
	if u.DisabledAt != nil {
		t := *u.DisabledAt
		u.DisabledAt = &t
	}
	return u
}

// addUserLocked inserts a user; the caller holds s.mu.
func (s *MemoryStore) addUserLocked(email, passwordHash, displayName, role string) (User, error) {
	if err := validRole(role); err != nil {
		return User{}, err
	}
	for _, u := range s.Users {
		if strings.ToLower(u.Email) == strings.ToLower(email) {
			return User{}, ErrEmailTaken
		}
	}
	u := User{
		ID: s.nextID("user"), Email: email, DisplayName: displayName, Role: role,
		PasswordHash: passwordHash, CreatedAt: time.Now().UTC(),
	}
	s.Users[u.ID] = u
	return copyUser(u), nil
}

func (s *MemoryStore) CreateFirstAdmin(ctx context.Context, email, passwordHash, displayName string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Users) > 0 {
		return User{}, ErrSetupClosed
	}
	return s.addUserLocked(email, passwordHash, displayName, RoleAdmin)
}

func (s *MemoryStore) CreateUser(ctx context.Context, email, passwordHash, displayName, role string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addUserLocked(email, passwordHash, displayName, role)
}

func (s *MemoryStore) CreateOAuthUser(ctx context.Context, provider, subject, email, displayName string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return User{}, err
	}
	if len(s.Users) == 0 {
		return User{}, ErrSetupRequired
	}
	key := oauthKey(provider, subject)
	u, err := s.addUserLocked(email, "", displayName, RoleViewer)
	if err != nil {
		return User{}, err
	}
	if _, exists := s.oauth[key]; exists {
		delete(s.Users, u.ID)
		return User{}, ErrConflict
	}
	s.oauth[key] = u.ID
	return u, nil
}

func (s *MemoryStore) UserByEmail(ctx context.Context, email string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.Users {
		if strings.ToLower(u.Email) == strings.ToLower(email) {
			return copyUser(u), nil
		}
	}
	return User{}, ErrNotFound
}

func (s *MemoryStore) UserByID(ctx context.Context, id string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.Users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return copyUser(u), nil
}

func (s *MemoryStore) CountUsers(ctx context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Users), nil
}

func (s *MemoryStore) CreateSession(ctx context.Context, userID string, tokenHash []byte, expiresAt time.Time, userAgent string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.Users[userID]; !ok {
		return ErrNotFound
	}
	key := string(tokenHash)
	if _, exists := s.sessions[key]; exists {
		return ErrConflict
	}
	now := time.Now().UTC()
	s.sessions[key] = memSession{
		tokenHash: bytes.Clone(tokenHash), userID: userID,
		createdAt: now, lastSeenAt: now, expiresAt: expiresAt.UTC(),
	}
	return nil
}

func (s *MemoryStore) SessionByTokenHash(ctx context.Context, tokenHash []byte, now time.Time) (Session, User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ms, ok := s.sessions[string(tokenHash)]
	if !ok || !ms.expiresAt.After(now) {
		return Session{}, User{}, ErrNotFound
	}
	u, ok := s.Users[ms.userID]
	if !ok || u.DisabledAt != nil {
		return Session{}, User{}, ErrNotFound
	}
	return Session{UserID: ms.userID, CreatedAt: ms.createdAt, LastSeenAt: ms.lastSeenAt, ExpiresAt: ms.expiresAt}, copyUser(u), nil
}

func (s *MemoryStore) TouchSession(ctx context.Context, tokenHash []byte, now, newExpiresAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := string(tokenHash)
	if ms, ok := s.sessions[key]; ok {
		ms.lastSeenAt, ms.expiresAt = now.UTC(), newExpiresAt.UTC()
		s.sessions[key] = ms
	}
	return nil
}

func (s *MemoryStore) DeleteSession(ctx context.Context, tokenHash []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, string(tokenHash))
	return nil
}

func (s *MemoryStore) DeleteUserSessions(ctx context.Context, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, ms := range s.sessions {
		if ms.userID == userID {
			delete(s.sessions, key)
		}
	}
	return nil
}

func (s *MemoryStore) UserByOAuthIdentity(ctx context.Context, provider, subject string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	userID, ok := s.oauth[oauthKey(provider, subject)]
	if !ok {
		return User{}, ErrNotFound
	}
	u, ok := s.Users[userID]
	if !ok {
		return User{}, ErrNotFound
	}
	return copyUser(u), nil
}

func (s *MemoryStore) LinkOAuthIdentity(ctx context.Context, provider, subject, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.Users[userID]; !ok {
		return ErrNotFound
	}
	key := oauthKey(provider, subject)
	if _, exists := s.oauth[key]; exists {
		return ErrConflict
	}
	s.oauth[key] = userID
	return nil
}
