// Package testutil holds helpers shared by tests in several packages.
package testutil

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/beacon-stack/morse/internal/config"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/db"
)

// SRT is a minimal valid subtitle file.
const SRT = "1\r\n00:00:01,000 --> 00:00:02,000\r\nHello\r\n"

// DB opens a migrated database in a temp folder.
func DB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(config.DatabaseConfig{Path: filepath.Join(t.TempDir(), "morse.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(d.SQL); err != nil {
		t.Fatal(err)
	}
	return d.SQL
}

// MediaRoot creates an empty media folder and returns its symlink-free path.
func MediaRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "media")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

// WriteFile creates a file (and its folders) and returns its path.
func WriteFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // stands in for a media file, which is world-readable
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// Exists reports whether a file is there.
func Exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// Provider is a fake subtitle provider. Results is what every search
// returns, with the language filled in from the query when left empty.
type Provider struct {
	mu          sync.Mutex
	Results     []provider.Subtitle
	File        *provider.File
	SearchErr   error
	DownloadErr error
	Searches    int
	Downloads   []string
}

// NewProvider returns a Provider that serves a valid subtitle file.
func NewProvider(results ...provider.Subtitle) *Provider {
	return &Provider{Results: results, File: &provider.File{Name: "sub.srt", Data: []byte(SRT)}}
}

// Name implements provider.Provider.
func (p *Provider) Name() string { return "fake" }

// Label implements provider.Provider.
func (p *Provider) Label() string { return "Fake Provider" }

// Supports implements provider.Provider.
func (p *Provider) Supports(provider.MediaType) bool { return true }

// ThrottledUntil reports no back-off.
func (p *Provider) ThrottledUntil() time.Time { return time.Time{} }

// Search implements provider.Provider.
func (p *Provider) Search(_ context.Context, q provider.Query) ([]provider.Subtitle, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Searches++
	if p.SearchErr != nil {
		return nil, p.SearchErr
	}
	out := make([]provider.Subtitle, 0, len(p.Results))
	for _, s := range p.Results {
		s.Provider = p.Name()
		if s.Language == "" {
			s.Language = q.Language
		}
		out = append(out, s)
	}
	return out, nil
}

// Download implements provider.Provider.
func (p *Provider) Download(_ context.Context, id string) (*provider.File, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Downloads = append(p.Downloads, id)
	if p.DownloadErr != nil {
		return nil, p.DownloadErr
	}
	return p.File, nil
}

// Set changes the provider's behaviour under its lock.
func (p *Provider) Set(fn func(p *Provider)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(p)
}

// DownloadCount is how many downloads were asked for.
func (p *Provider) DownloadCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.Downloads)
}

// SearchCount is how many searches were run.
func (p *Provider) SearchCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.Searches
}
