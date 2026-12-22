package auth

import (
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
)

type registerRequest struct {
	Email    string `json:"email" validate:"required,email,max=254"`
	Password string `json:"password" validate:"required,min=8"`
	Name     string `json:"name" validate:"required,max=100"`
	// Pointers, so a missing coordinate is an error but 0 is a valid one.
	Lat *float64 `json:"lat" validate:"required,gte=-90,lte=90"`
	Lng *float64 `json:"lng" validate:"required,gte=-180,lte=180"`
}

type loginRequest struct {
	Email    string `json:"email" validate:"required"`
	Password string `json:"password" validate:"required"`
}

type meResponse struct {
	ID    uuid.UUID `json:"id"`
	Role  string    `json:"role"`
	Email *string   `json:"email"`
	Name  string    `json:"name"`
}

func (s *Service) Register(w http.ResponseWriter, r *http.Request) error {
	req, err := httpx.Decode[registerRequest](r)
	if err != nil {
		return err
	}
	// bcrypt's limit is 72 bytes, while the validator's max counts characters.
	if len(req.Password) > 72 {
		return apierr.ErrValidation.WithDetails(map[string]any{"password": "must be at most 72 bytes"})
	}
	sess, err := s.register(r.Context(), req)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, sess)
}

func (s *Service) Login(w http.ResponseWriter, r *http.Request) error {
	req, err := httpx.Decode[loginRequest](r)
	if err != nil {
		return err
	}
	sess, err := s.login(r.Context(), req)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, sess)
}

func (s *Service) Me(w http.ResponseWriter, r *http.Request) error {
	p, _ := From(r.Context())
	me, err := s.store.GetMe(r.Context(), p.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return apierr.ErrUnauthenticated // valid token, but the account is gone
	}
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, meResponse{ID: me.ID, Role: me.Role, Email: me.Email, Name: me.Name})
}
