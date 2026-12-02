package profile_test

import (
	"context"
	"errors"
	"testing"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/profile"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/testutil"
)

func input(name string, langs ...string) profile.Input {
	in := profile.Input{Name: name, MinScoreEpisode: 90, MinScoreMovie: 70, UpgradeAllowed: true, UpgradeDays: 7}
	for _, l := range langs {
		// Raw text on purpose: the service is what normalises it.
		in.Items = append(in.Items, profile.Item{Language: language.Code(l)})
	}
	return in
}

func TestDefaultProfileRules(t *testing.T) {
	ctx := context.Background()
	s := profile.New(testutil.DB(t))

	if _, err := s.Default(ctx); !errors.Is(err, profile.ErrNotFound) {
		t.Fatalf("Default with no profiles: %v; want ErrNotFound", err)
	}

	// The first profile is the default even when it does not ask to be.
	first, err := s.Create(ctx, input("English", "English"))
	if err != nil {
		t.Fatal(err)
	}
	if !first.IsDefault || first.Items[0].Language != "en" {
		t.Fatalf("first = %+v; want the default, with the language normalised to en", first)
	}

	second, err := s.Create(ctx, input("Portuguese", "pt_BR", "en"))
	if err != nil {
		t.Fatal(err)
	}
	if second.IsDefault || second.Items[0].Language != "pt-br" {
		t.Fatalf("second = %+v", second)
	}

	// The default cannot be demoted or deleted directly: videos would be
	// left with no profile to follow.
	in := input("English", "en")
	if _, err := s.Update(ctx, first.ID, in); !errors.Is(err, profile.ErrIsDefault) {
		t.Fatalf("demoting the default: %v; want ErrIsDefault", err)
	}
	if err := s.Delete(ctx, first.ID); !errors.Is(err, profile.ErrIsDefault) {
		t.Fatalf("deleting the default: %v; want ErrIsDefault", err)
	}

	// Promoting another profile demotes the old default in one step.
	in = input("Portuguese", "pt-BR")
	in.IsDefault = true
	if _, err := s.Update(ctx, second.ID, in); err != nil {
		t.Fatal(err)
	}
	def, err := s.Default(ctx)
	if err != nil || def.ID != second.ID {
		t.Fatalf("default = %+v, %v; want the second profile", def, err)
	}
	if got, _ := s.Get(ctx, first.ID); got.IsDefault {
		t.Fatal("the old default is still marked default")
	}

	// A video whose own profile is gone follows the default.
	if err := s.Delete(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	eff, err := s.Effective(ctx, first.ID)
	if err != nil || eff.ID != second.ID {
		t.Fatalf("Effective for a deleted profile = %+v, %v; want the default", eff, err)
	}
	// The last profile may be deleted even though it is the default.
	if err := s.Delete(ctx, second.ID); err != nil {
		t.Fatalf("deleting the last profile: %v", err)
	}
}

func TestValidation(t *testing.T) {
	ctx := context.Background()
	s := profile.New(testutil.DB(t))
	if _, err := s.Create(ctx, input("One", "en")); err != nil {
		t.Fatal(err)
	}

	bad := map[string]profile.Input{
		"no name":          input("  ", "en"),
		"no languages":     input("Empty"),
		"unknown language": input("Bad", "klingonese"),
		"same twice":       input("Twice", "en", "English"),
	}
	high := input("High", "en")
	high.MinScoreEpisode = 101
	bad["score over 100"] = high
	for name, in := range bad {
		if _, err := s.Create(ctx, in); !errors.Is(err, profile.ErrInvalid) {
			t.Errorf("%s: %v; want ErrInvalid", name, err)
		}
	}
	if _, err := s.Create(ctx, input("One", "fr")); !errors.Is(err, profile.ErrNameTaken) {
		t.Errorf("duplicate name: %v; want ErrNameTaken", err)
	}

	// The same language may appear as a full and as a forced subtitle.
	in := input("Both", "en", "en")
	in.Items[1].Forced = true
	p, err := s.Create(ctx, in)
	if err != nil {
		t.Fatalf("full + forced: %v", err)
	}
	if p.MinScore(provider.Episode) != 90 || p.MinScore(provider.Movie) != 70 {
		t.Errorf("thresholds = %d / %d", p.MinScore(provider.Episode), p.MinScore(provider.Movie))
	}
}
