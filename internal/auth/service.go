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
	// Always a customer: nobody can sign up as a rider, a restaurant or an admin.
	a, err := s.CreateAccount(ctx, Customer, req.Email, req.Password, func(ctx context.Context, q *db.Queries, id uuid.UUID) error {
		return q.CreateCustomer(ctx, db.CreateCustomerParams{ID: id, Name: req.Name, Lat: *req.Lat, Lng: *req.Lng})
	})
	return session{Token: a.Token, Role: Customer, ID: a.ID}, err
}

type Account struct {
	ID    uuid.UUID
	Email string
	Token string
}

// CreateAccount saves a login and its profile (customer, restaurant or rider) together.
func (s *Service) CreateAccount(ctx context.Context, role Role, rawEmail, password string,
	profile func(context.Context, *db.Queries, uuid.UUID) error) (Account, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return Account{}, err
	}
	id, email, h := uuid.New(), normalizeEmail(rawEmail), string(hash)
	err = s.store.WithTx(ctx, func(q *db.Queries) error {
		if err := q.CreateUser(ctx, db.CreateUserParams{ID: id, Email: &email, PasswordHash: &h, Role: string(role)}); err != nil {
			return err
		}
		return profile(ctx, q, id)
	})
	// The unique index decides, not a SELECT first: two sign-ups with the same
	// email at the same moment would both pass a SELECT.
	if store.IsUniqueViolation(err) {
		return Account{}, apierr.ErrEmailTaken
	}
	if err != nil {
		return Account{}, err
	}
	token, err := s.tokens.Issue(id, role)
	return Account{ID: id, Email: email, Token: token}, err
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
