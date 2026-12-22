package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/store"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

type Service struct {
	store  *store.Store
	tokens *Tokens
	// dummyHash is compared when the email doesn't exist, so a login attempt takes
	// the same time either way and can't be used to find registered emails.
	dummyHash []byte
}

func NewService(s *store.Store, t *Tokens) (*Service, error) {
	dummy, err := bcrypt.GenerateFromPassword([]byte("no such user"), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	return &Service{store: s, tokens: t, dummyHash: dummy}, nil
}

type session struct {
	Token string    `json:"token"`
	Role  Role      `json:"role"`
	ID    uuid.UUID `json:"id"`
}

func (s *Service) newSession(id uuid.UUID, role Role) (session, error) {
	token, err := s.tokens.Issue(id, role)
	return session{Token: token, Role: role, ID: id}, err
}

// SeedAdmin creates the admin from the env, or updates its password if the env changed.
func (s *Service) SeedAdmin(ctx context.Context, email, password string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	h := string(hash)
	rows, err := s.store.UpsertAdmin(ctx, db.UpsertAdminParams{ID: uuid.New(), Email: &email, PasswordHash: &h})
	if err == nil && rows == 0 {
		return fmt.Errorf("ADMIN_EMAIL already belongs to a non-admin account")
	}
	return err
}

func (s *Service) register(ctx context.Context, req registerRequest) (session, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return session{}, err
	}
	id, email, h := uuid.New(), normalizeEmail(req.Email), string(hash)
	err = s.store.WithTx(ctx, func(q *db.Queries) error {
		if err := q.CreateUser(ctx, db.CreateUserParams{ID: id, Email: &email, PasswordHash: &h, Role: string(Customer)}); err != nil {
			return err
		}
		return q.CreateCustomer(ctx, db.CreateCustomerParams{ID: id, Name: req.Name, Lat: *req.Lat, Lng: *req.Lng})
	})
	// The unique index decides, not a SELECT first: two sign-ups with the same
	// email at the same moment would both pass a SELECT.
	if store.IsUniqueViolation(err) {
		return session{}, apierr.ErrEmailTaken
	}
	if err != nil {
		return session{}, err
	}
	return s.newSession(id, Customer)
}

func (s *Service) login(ctx context.Context, req loginRequest) (session, error) {
	email := normalizeEmail(req.Email)
	user, err := s.store.GetLogin(ctx, &email)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return session{}, err
	}
	found := err == nil && user.PasswordHash != nil
	hash := s.dummyHash
	if found {
		hash = []byte(*user.PasswordHash)
	}
	match := bcrypt.CompareHashAndPassword(hash, []byte(req.Password)) == nil
	if !found || !match {
		return session{}, apierr.ErrInvalidCredentials
	}
	return s.newSession(user.ID, Role(user.Role))
}

func normalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }
