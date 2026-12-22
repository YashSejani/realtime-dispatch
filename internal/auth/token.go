// Package auth handles users, passwords, JWTs and role checks.
package auth

import (
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

type Role string

const (
	Customer   Role = "customer"
	Restaurant Role = "restaurant"
	Rider      Role = "rider"
	Admin      Role = "admin"
)

func (r Role) valid() bool {
	return r == Customer || r == Restaurant || r == Rider || r == Admin
}

const TokenTTL = 24 * time.Hour

// Principal is who is calling. ID is the user id, which is also the customer,
// restaurant or rider id.
type Principal struct {
	ID   uuid.UUID
	Role Role
}

type claims struct {
	Role Role `json:"role"`
	jwt.RegisteredClaims
}

type Tokens struct{ secret []byte }

func NewTokens(secret string) *Tokens { return &Tokens{secret: []byte(secret)} }

func (t *Tokens) Issue(id uuid.UUID, role Role) (string, error) {
	now := time.Now()
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims{
		Role: role,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   id.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(TokenTTL)),
		},
	}).SignedString(t.secret)
}

func (t *Tokens) Verify(token string) (Principal, error) {
	var c claims
	_, err := jwt.ParseWithClaims(token, &c,
		func(*jwt.Token) (any, error) { return t.secret, nil },
		// Pinning the algorithm blocks tokens that claim "none" or another algorithm.
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired())
	if err != nil {
		return Principal{}, err
	}
	id, err := uuid.Parse(c.Subject)
	if err != nil {
		return Principal{}, fmt.Errorf("bad subject: %w", err)
	}
	if !c.Role.valid() {
		return Principal{}, fmt.Errorf("unknown role %q", c.Role)
	}
	return Principal{ID: id, Role: c.Role}, nil
}
