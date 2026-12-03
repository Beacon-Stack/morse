// Package accounts keeps the accounts people enter for subtitle providers
// that need one (OpenSubtitles) and hands them to those providers.
//
// A password is stored as entered, in the providers table: Morse has to
// send it to the provider, so it cannot be hashed, and a key to encrypt
// it with would sit in the same folder. What protects it is the database
// file's mode (0600, see internal/db) and that nothing here or in the API
// ever returns it: only the username comes back out.
package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/beacon-stack/morse/internal/core/provider"
	dbgen "github.com/beacon-stack/morse/internal/db/generated"
)

// Errors callers can tell apart.
var (
	// ErrUnknownProvider means no provider has that name.
	ErrUnknownProvider = errors.New("unknown provider")
	// ErrNoAccount means the provider does not use an account.
	ErrNoAccount = errors.New("this provider does not use an account")
	// ErrInvalid means the username or password is missing.
	ErrInvalid = errors.New("a username and a password are required")
)

// settings is the JSON kept in providers.settings.
type settings struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Service stores provider accounts and applies them.
type Service struct {
	q         *dbgen.Queries
	providers []provider.Provider
	now       func() time.Time
}

// New returns a Service for the given providers.
func New(sqlDB *sql.DB, providers []provider.Provider) *Service {
	return &Service{q: dbgen.New(sqlDB), providers: providers, now: time.Now}
}

func (s *Service) find(name string) (provider.WithAccount, error) {
	for _, p := range s.providers {
		if p.Name() != name {
			continue
		}
		if wa, ok := p.(provider.WithAccount); ok {
			return wa, nil
		}
		return nil, ErrNoAccount
	}
	return nil, fmt.Errorf("%w: %q", ErrUnknownProvider, name)
}

// stored reads a provider's saved account; ok is false when there is none.
func (s *Service) stored(ctx context.Context, name string) (settings, bool, error) {
	row, err := s.q.GetProviderByName(ctx, name)
	if errors.Is(err, sql.ErrNoRows) {
		return settings{}, false, nil
	}
	if err != nil {
		return settings{}, false, fmt.Errorf("reading the %s account: %w", name, err)
	}
	var st settings
	if err := json.Unmarshal([]byte(row.Settings), &st); err != nil {
		// Never include the stored text in the error: it holds a password.
		return settings{}, false, fmt.Errorf("the stored %s account is unreadable", name)
	}
	return st, st.Username != "" && st.Password != "", nil
}

// apply gives a provider its saved account, or signs it out.
func (s *Service) apply(ctx context.Context, p provider.WithAccount) error {
	st, ok, err := s.stored(ctx, p.Name())
	if err != nil {
		return err
	}
	if !ok {
		p.SetAccount("", "")
		return nil
	}
	p.SetAccount(st.Username, st.Password)
	return nil
}

// Load gives every provider its saved account. Call it once at startup.
func (s *Service) Load(ctx context.Context) error {
	var errs []error
	for _, p := range s.providers {
		if wa, ok := p.(provider.WithAccount); ok {
			errs = append(errs, s.apply(ctx, wa))
		}
	}
	return errors.Join(errs...)
}

// Set signs in with the account and, only if the provider accepts it,
// saves it. A refused or untested account is not kept, and the provider
// goes back to the account it had.
func (s *Service) Set(ctx context.Context, name, username, password string) (provider.AccountStatus, error) {
	p, err := s.find(name)
	if err != nil {
		return provider.AccountStatus{}, err
	}
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return provider.AccountStatus{}, ErrInvalid
	}

	p.SetAccount(username, password)
	status, err := p.SignIn(ctx)
	if err != nil {
		if restoreErr := s.apply(ctx, p); restoreErr != nil {
			p.SetAccount("", "")
		}
		return provider.AccountStatus{}, err
	}

	// The password is written to the database on purpose; see the
	// package comment.
	raw, err := json.Marshal(settings{Username: username, Password: password}) //nolint:gosec // G117: stored, never returned
	if err != nil {
		return provider.AccountStatus{}, err
	}
	stamp := s.now().UTC().Format(time.RFC3339)
	if err := s.q.UpsertProviderSettings(ctx, dbgen.UpsertProviderSettingsParams{
		ID: uuid.New().String(), Kind: name, Name: name, Settings: string(raw), CreatedAt: stamp, UpdatedAt: stamp,
	}); err != nil {
		return provider.AccountStatus{}, fmt.Errorf("saving the %s account: %w", name, err)
	}
	return status, nil
}

// Clear forgets a provider's account.
func (s *Service) Clear(ctx context.Context, name string) error {
	p, err := s.find(name)
	if err != nil {
		return err
	}
	if err := s.q.DeleteProvider(ctx, name); err != nil {
		return fmt.Errorf("removing the %s account: %w", name, err)
	}
	p.SetAccount("", "")
	return nil
}

// Test signs in with the saved account and reports what the provider says.
func (s *Service) Test(ctx context.Context, name string) (provider.AccountStatus, error) {
	p, err := s.find(name)
	if err != nil {
		return provider.AccountStatus{}, err
	}
	return p.SignIn(ctx)
}

// Username returns the account a provider is using, or "".
func (s *Service) Username(name string) string {
	p, err := s.find(name)
	if err != nil {
		return ""
	}
	u, _ := p.Account()
	return u
}
