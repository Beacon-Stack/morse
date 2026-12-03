// Package profile manages language profiles: which subtitle languages a
// video should have, and how good a match must be before Morse downloads
// it without being asked.
//
// One profile is the default. A tracked video with no profile of its own
// follows whichever profile is the default at the time.
package profile

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/provider"
	dbgen "github.com/beacon-stack/morse/internal/db/generated"
)

// Defaults for a new profile. The thresholds sit just under what the right
// video scores on identity alone (92% for an episode, 76% for a movie; see
// the scoring package), so a correct match is downloaded and a wrong
// episode never is.
const (
	DefaultMinScoreEpisode = 90
	DefaultMinScoreMovie   = 70
	DefaultUpgradeDays     = 7
	// MaxItems caps the languages in one profile.
	MaxItems = 20
)

// Errors callers map to HTTP statuses.
var (
	ErrNotFound = errors.New("language profile not found")
	// ErrInvalid wraps a problem with the profile a caller sent.
	ErrInvalid = errors.New("invalid language profile")
	// ErrNameTaken means another profile already has the name.
	ErrNameTaken = errors.New("a language profile with that name already exists")
	// ErrIsDefault means the default profile cannot be deleted or demoted
	// directly; another profile has to be made the default instead.
	ErrIsDefault = errors.New("this is the default language profile; make another profile the default first")
)

// Item is one wanted subtitle: a language, and whether it is the forced
// (foreign-parts-only) track.
type Item struct {
	Language language.Code `json:"language"`
	// Forced asks for the forced subtitle of the language, which is
	// tracked separately from the full one.
	Forced bool `json:"forced"`
	// HearingImpaired is a preference, not a requirement: such subtitles
	// rank higher, and any subtitle in the language still counts.
	HearingImpaired bool `json:"hearing_impaired"`
}

// Profile is a language profile.
type Profile struct {
	ID              string
	Name            string
	IsDefault       bool
	Items           []Item
	MinScoreEpisode int // percent
	MinScoreMovie   int // percent
	UpgradeAllowed  bool
	UpgradeDays     int
	CreatedAt       string
	UpdatedAt       string
}

// MinScore is the lowest score percentage Morse downloads on its own for
// this kind of video.
func (p *Profile) MinScore(m provider.MediaType) int {
	if m == provider.Movie {
		return p.MinScoreMovie
	}
	return p.MinScoreEpisode
}

// Input is what a caller supplies to create or replace a profile.
type Input struct {
	Name            string
	IsDefault       bool
	Items           []Item
	MinScoreEpisode int
	MinScoreMovie   int
	UpgradeAllowed  bool
	UpgradeDays     int
}

// Service stores language profiles.
type Service struct {
	sql *sql.DB
	q   *dbgen.Queries
	now func() time.Time
}

// New returns a Service backed by the database.
func New(sqlDB *sql.DB) *Service {
	return &Service{sql: sqlDB, q: dbgen.New(sqlDB), now: time.Now}
}

func (s *Service) stamp() string { return s.now().UTC().Format(time.RFC3339) }

// normalize checks an Input and puts it in canonical form.
func normalize(in Input) (Input, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 100 {
		return in, fmt.Errorf("%w: a name of 1 to 100 characters is required", ErrInvalid)
	}
	if len(in.Items) == 0 || len(in.Items) > MaxItems {
		return in, fmt.Errorf("%w: between 1 and %d languages are required", ErrInvalid, MaxItems)
	}
	items := make([]Item, 0, len(in.Items))
	type key struct {
		lang   language.Code
		forced bool
	}
	seen := map[key]bool{}
	for _, it := range in.Items {
		code, err := language.Parse(it.Language.String())
		if err != nil {
			return in, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		k := key{code, it.Forced}
		if seen[k] {
			return in, fmt.Errorf("%w: %s is listed twice", ErrInvalid, code)
		}
		seen[k] = true
		items = append(items, Item{Language: code, Forced: it.Forced, HearingImpaired: it.HearingImpaired})
	}
	in.Items = items
	for name, v := range map[string]int{"min_score_episode": in.MinScoreEpisode, "min_score_movie": in.MinScoreMovie} {
		if v < 0 || v > 100 {
			return in, fmt.Errorf("%w: %s must be between 0 and 100", ErrInvalid, name)
		}
	}
	if in.UpgradeDays < 0 || in.UpgradeDays > 365 {
		return in, fmt.Errorf("%w: upgrade_days must be between 0 and 365", ErrInvalid)
	}
	return in, nil
}

func fromRow(r dbgen.LanguageProfile) (*Profile, error) {
	p := &Profile{
		ID: r.ID, Name: r.Name, IsDefault: r.IsDefault == 1,
		MinScoreEpisode: int(r.MinScoreEpisode), MinScoreMovie: int(r.MinScoreMovie),
		UpgradeAllowed: r.UpgradeAllowed == 1, UpgradeDays: int(r.UpgradeDays),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
	if err := json.Unmarshal([]byte(r.Items), &p.Items); err != nil {
		return nil, fmt.Errorf("language profile %s has unreadable items: %w", r.ID, err)
	}
	if p.Items == nil {
		p.Items = []Item{}
	}
	return p, nil
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// List returns every profile, by name.
func (s *Service) List(ctx context.Context) ([]*Profile, error) {
	rows, err := s.q.ListLanguageProfiles(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing language profiles: %w", err)
	}
	out := make([]*Profile, 0, len(rows))
	for _, r := range rows {
		p, err := fromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// Get returns one profile or ErrNotFound.
func (s *Service) Get(ctx context.Context, id string) (*Profile, error) {
	r, err := s.q.GetLanguageProfile(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading language profile: %w", err)
	}
	return fromRow(r)
}

// Default returns the default profile, or ErrNotFound when there are no
// profiles at all.
func (s *Service) Default(ctx context.Context) (*Profile, error) {
	r, err := s.q.GetDefaultLanguageProfile(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading the default language profile: %w", err)
	}
	return fromRow(r)
}

// Effective returns the profile a video follows: its own when id names one
// that still exists, the default otherwise. ErrNotFound means there is no
// profile to follow.
func (s *Service) Effective(ctx context.Context, id string) (*Profile, error) {
	if id != "" {
		p, err := s.Get(ctx, id)
		if err == nil || !errors.Is(err, ErrNotFound) {
			return p, err
		}
	}
	return s.Default(ctx)
}

// Create adds a profile. The first profile is always the default.
func (s *Service) Create(ctx context.Context, in Input) (*Profile, error) {
	in, err := normalize(in)
	if err != nil {
		return nil, err
	}
	items, err := json.Marshal(in.Items)
	if err != nil {
		return nil, err
	}
	var out *Profile
	err = s.tx(ctx, func(q *dbgen.Queries) error {
		n, err := q.CountLanguageProfiles(ctx)
		if err != nil {
			return err
		}
		if n == 0 {
			in.IsDefault = true
		}
		if in.IsDefault {
			if err := q.ClearDefaultLanguageProfile(ctx); err != nil {
				return err
			}
		}
		now := s.stamp()
		row, err := q.CreateLanguageProfile(ctx, dbgen.CreateLanguageProfileParams{
			ID: uuid.NewString(), Name: in.Name, IsDefault: b2i(in.IsDefault), Items: string(items),
			MinScoreEpisode: int64(in.MinScoreEpisode), MinScoreMovie: int64(in.MinScoreMovie),
			UpgradeAllowed: b2i(in.UpgradeAllowed), UpgradeDays: int64(in.UpgradeDays),
			CreatedAt: now, UpdatedAt: now,
		})
		if err != nil {
			return err
		}
		out, err = fromRow(row)
		return err
	})
	if err != nil {
		return nil, storeError("creating language profile", err)
	}
	return out, nil
}

// Update replaces a profile. Making it the default demotes the previous
// default; the default itself cannot be demoted (ErrIsDefault), because
// that would leave videos with no profile to follow.
func (s *Service) Update(ctx context.Context, id string, in Input) (*Profile, error) {
	in, err := normalize(in)
	if err != nil {
		return nil, err
	}
	items, err := json.Marshal(in.Items)
	if err != nil {
		return nil, err
	}
	var out *Profile
	err = s.tx(ctx, func(q *dbgen.Queries) error {
		cur, err := q.GetLanguageProfile(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.IsDefault == 1 && !in.IsDefault {
			return ErrIsDefault
		}
		if in.IsDefault && cur.IsDefault == 0 {
			if err := q.ClearDefaultLanguageProfile(ctx); err != nil {
				return err
			}
		}
		row, err := q.UpdateLanguageProfile(ctx, dbgen.UpdateLanguageProfileParams{
			ID: id, Name: in.Name, IsDefault: b2i(in.IsDefault), Items: string(items),
			MinScoreEpisode: int64(in.MinScoreEpisode), MinScoreMovie: int64(in.MinScoreMovie),
			UpgradeAllowed: b2i(in.UpgradeAllowed), UpgradeDays: int64(in.UpgradeDays),
			UpdatedAt: s.stamp(),
		})
		if err != nil {
			return err
		}
		out, err = fromRow(row)
		return err
	})
	if err != nil {
		return nil, storeError("updating language profile", err)
	}
	return out, nil
}

// Delete removes a profile. Videos that used it fall back to the default.
// The default profile cannot be deleted unless it is the only one.
func (s *Service) Delete(ctx context.Context, id string) error {
	err := s.tx(ctx, func(q *dbgen.Queries) error {
		cur, err := q.GetLanguageProfile(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.IsDefault == 1 {
			n, err := q.CountLanguageProfiles(ctx)
			if err != nil {
				return err
			}
			if n > 1 {
				return ErrIsDefault
			}
		}
		_, err = q.DeleteLanguageProfile(ctx, id)
		return err
	})
	if err != nil {
		return storeError("deleting language profile", err)
	}
	return nil
}

func (s *Service) tx(ctx context.Context, fn func(q *dbgen.Queries) error) error {
	tx, err := s.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit()
}

// storeError keeps the package's own errors as they are and labels the rest.
func storeError(what string, err error) error {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrIsDefault), errors.Is(err, ErrInvalid):
		return err
	case strings.Contains(err.Error(), "language_profiles.name"):
		return ErrNameTaken
	}
	return fmt.Errorf("%s: %w", what, err)
}
