package accounts

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/testutil"
)

// fakeProvider accepts one password and records what it is given.
type fakeProvider struct {
	provider.Provider
	name               string
	username, password string
	accepts            string
	signIns            int
}

func (f *fakeProvider) Name() string { return f.name }
func (f *fakeProvider) SetAccount(u, p string) {
	f.username, f.password = u, p
}
func (f *fakeProvider) Account() (string, bool) { return f.username, f.username != "" }
func (f *fakeProvider) Ready() (bool, string) {
	if f.username == "" {
		return false, "no account"
	}
	return true, ""
}
func (f *fakeProvider) SignIn(context.Context) (provider.AccountStatus, error) {
	f.signIns++
	if f.password != f.accepts {
		return provider.AccountStatus{}, provider.ErrBadCredentials
	}
	return provider.AccountStatus{DailyDownloads: 20}, nil
}

// plainProvider needs no account.
type plainProvider struct{ provider.Provider }

func (plainProvider) Name() string { return "plain" }

func TestSet_SavesOnlyAnAccountTheProviderAccepts(t *testing.T) {
	ctx := context.Background()
	sqlDB := testutil.DB(t)
	p := &fakeProvider{name: "opensubtitles", accepts: "right"}
	svc := New(sqlDB, []provider.Provider{plainProvider{}, p})

	if _, err := svc.Set(ctx, "opensubtitles", "me", "wrong"); !errors.Is(err, provider.ErrBadCredentials) {
		t.Fatalf("Set with a wrong password = %v, want ErrBadCredentials", err)
	}
	if _, ok, _ := svc.stored(ctx, "opensubtitles"); ok {
		t.Fatal("a refused account was saved")
	}
	if u, ok := p.Account(); ok {
		t.Fatalf("the provider kept the refused account %q", u)
	}

	st, err := svc.Set(ctx, "opensubtitles", "  me ", "right")
	if err != nil || st.DailyDownloads != 20 {
		t.Fatalf("Set = %+v %v", st, err)
	}

	// A restart: a new provider gets the saved account from the database.
	p2 := &fakeProvider{name: "opensubtitles", accepts: "right"}
	svc2 := New(sqlDB, []provider.Provider{p2})
	if err := svc2.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if p2.username != "me" || p2.password != "right" {
		t.Fatalf("after Load the provider has %q, want the saved account", p2.username)
	}
	if svc2.Username("opensubtitles") != "me" {
		t.Fatalf("Username = %q", svc2.Username("opensubtitles"))
	}

	// Replacing it with a refused one keeps the working account.
	if _, err := svc2.Set(ctx, "opensubtitles", "me", "typo"); !errors.Is(err, provider.ErrBadCredentials) {
		t.Fatalf("Set = %v", err)
	}
	if p2.password != "right" {
		t.Fatal("a refused replacement displaced the working account")
	}
	if st, ok, _ := svc2.stored(ctx, "opensubtitles"); !ok || st.Password != "right" {
		t.Fatal("a refused replacement changed the saved account")
	}

	if err := svc2.Clear(ctx, "opensubtitles"); err != nil {
		t.Fatal(err)
	}
	if _, ok := p2.Account(); ok {
		t.Fatal("Clear left the provider signed in")
	}
	if _, ok, _ := svc2.stored(ctx, "opensubtitles"); ok {
		t.Fatal("Clear left the account in the database")
	}
}

func TestSet_Refusals(t *testing.T) {
	ctx := context.Background()
	p := &fakeProvider{name: "opensubtitles", accepts: "right"}
	svc := New(testutil.DB(t), []provider.Provider{plainProvider{}, p})

	if _, err := svc.Set(ctx, "nope", "u", "p"); !errors.Is(err, ErrUnknownProvider) {
		t.Errorf("unknown provider: %v", err)
	}
	if _, err := svc.Set(ctx, "plain", "u", "p"); !errors.Is(err, ErrNoAccount) {
		t.Errorf("provider without accounts: %v", err)
	}
	for _, c := range [][2]string{{"", "p"}, {"u", ""}, {"   ", "p"}} {
		if _, err := svc.Set(ctx, "opensubtitles", c[0], c[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("Set(%q, %q) = %v, want ErrInvalid", c[0], c[1], err)
		}
	}
	if p.signIns != 0 {
		t.Errorf("%d sign-ins were attempted for requests that could not be valid", p.signIns)
	}
}

func TestStored_UnreadableSettingsDoNotLeak(t *testing.T) {
	ctx := context.Background()
	sqlDB := testutil.DB(t)
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO providers (id, kind, name, settings, created_at, updated_at)
		VALUES ('1', 'opensubtitles', 'opensubtitles', '{"password":"s3cret"', 'x', 'x')`); err != nil {
		t.Fatal(err)
	}
	svc := New(sqlDB, []provider.Provider{&fakeProvider{name: "opensubtitles"}})
	err := svc.Load(ctx)
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("Load = %v, want an error that does not quote the stored text", err)
	}
}
