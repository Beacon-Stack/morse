// Package search asks every subtitle provider for candidates, scores them
// against the video and returns them best first.
package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/scoring"
)

// ErrUnknownProvider means no provider has the requested name.
var ErrUnknownProvider = errors.New("unknown provider")

// throttler is implemented by providers that can report a back-off.
type throttler interface {
	ThrottledUntil() time.Time
}

// Service searches the configured providers.
type Service struct {
	providers []provider.Provider
	logger    *slog.Logger
	metrics   *serviceMetrics
}

// New returns a Service. Provider order is the order of preference: when
// two candidates are otherwise equal, the earlier provider's wins.
func New(logger *slog.Logger, providers ...provider.Provider) *Service {
	return &Service{providers: providers, logger: logger}
}

// Providers returns the providers in order of preference.
func (s *Service) Providers() []provider.Provider { return s.providers }

// Provider returns the provider with the given name.
func (s *Service) Provider(name string) (provider.Provider, error) {
	for _, p := range s.providers {
		if p.Name() == name {
			return p, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrUnknownProvider, name)
}

// ThrottledUntil reports when a provider may be used again; the zero time
// means it is available now.
func ThrottledUntil(p provider.Provider) time.Time {
	if t, ok := p.(throttler); ok {
		return t.ThrottledUntil()
	}
	return time.Time{}
}

// Request is one search: a video and the languages wanted for it.
type Request struct {
	// Video describes the file. Its Query.Language is ignored; Languages
	// is used instead.
	Video     scoring.Video
	Languages []language.Code
	// Providers limits the search to these provider names. Empty means
	// every provider that supports the media type.
	Providers []string
}

// Candidate is a subtitle a provider offered, with its rating.
type Candidate struct {
	provider.Subtitle
	Score scoring.Result
}

// ProviderOutcome says how one provider's part of the search went, so a
// caller can tell "nothing found" from "could not ask".
type ProviderOutcome struct {
	Name  string
	Label string
	// Status is "ok", "skipped", "throttled" or "error".
	Status string
	// Found is how many candidates the provider contributed.
	Found int
	// Detail explains a status other than "ok".
	Detail string
	// ThrottledUntil is set when Status is "throttled".
	ThrottledUntil time.Time
}

// Outcome statuses.
const (
	StatusOK        = "ok"
	StatusSkipped   = "skipped"
	StatusThrottled = "throttled"
	StatusError     = "error"
)

// Response is the result of a search.
type Response struct {
	// Candidates are sorted best first.
	Candidates []Candidate
	// Providers has one entry per provider that was considered.
	Providers []ProviderOutcome
}

// Search queries the providers concurrently. A provider that fails does
// not fail the search: its error is reported in Response.Providers and the
// other providers' candidates are still returned.
func (s *Service) Search(ctx context.Context, req Request) (Response, error) {
	q := req.Video.Query
	if !q.MediaType.Valid() {
		return Response{}, fmt.Errorf("media type must be %q or %q", provider.Episode, provider.Movie)
	}
	if len(req.Languages) == 0 {
		return Response{}, fmt.Errorf("at least one language is required")
	}
	wanted := map[string]bool{}
	for _, name := range req.Providers {
		if _, err := s.Provider(name); err != nil {
			return Response{}, err
		}
		wanted[name] = true
	}

	outcomes := make([]ProviderOutcome, len(s.providers))
	found := make([][]Candidate, len(s.providers))
	var wg sync.WaitGroup
	for i, p := range s.providers {
		outcomes[i] = ProviderOutcome{Name: p.Name(), Label: p.Label(), Status: StatusOK}
		switch {
		case len(wanted) > 0 && !wanted[p.Name()]:
			outcomes[i].Status, outcomes[i].Detail = StatusSkipped, "not selected for this search"
			continue
		case !p.Supports(q.MediaType):
			outcomes[i].Status, outcomes[i].Detail = StatusSkipped, fmt.Sprintf("does not carry %s subtitles", q.MediaType)
			continue
		}
		// A provider waiting for an account is not an error: say what is
		// missing and leave it out.
		if wa, ok := p.(provider.WithAccount); ok {
			if ready, reason := wa.Ready(); !ready {
				outcomes[i].Status, outcomes[i].Detail = StatusSkipped, reason
				continue
			}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			found[i], outcomes[i] = s.searchOne(ctx, p, req, outcomes[i])
		}()
	}
	wg.Wait()

	var all []Candidate
	for _, list := range found {
		all = append(all, list...)
	}
	order := map[string]int{}
	for i, p := range s.providers {
		order[p.Name()] = i
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.Score.Score != b.Score.Score {
			return a.Score.Score > b.Score.Score
		}
		if order[a.Provider] != order[b.Provider] {
			return order[a.Provider] < order[b.Provider]
		}
		if a.DownloadCount != b.DownloadCount {
			return a.DownloadCount > b.DownloadCount
		}
		return a.ID < b.ID
	})
	return Response{Candidates: all, Providers: outcomes}, nil
}

// searchOne runs one provider for every requested language.
func (s *Service) searchOne(ctx context.Context, p provider.Provider, req Request, out ProviderOutcome) ([]Candidate, ProviderOutcome) {
	var list []Candidate
	for _, lang := range req.Languages {
		q := req.Video.Query
		q.Language = lang
		start := time.Now()
		subs, err := p.Search(ctx, q)
		s.metrics.searched(p.Name(), start, len(subs), err)
		if err != nil {
			var throttled *provider.ThrottledError
			if errors.As(err, &throttled) {
				out.Status, out.Detail, out.ThrottledUntil = StatusThrottled, throttled.Reason, throttled.Until
			} else {
				out.Status, out.Detail = StatusError, err.Error()
				s.logger.Warn("subtitle provider search failed", "provider", p.Name(), "language", lang, "error", err)
			}
			// Keep what earlier languages returned; stop asking a
			// provider that is failing.
			break
		}
		video := req.Video
		video.Query = q
		for _, sub := range subs {
			if !usable(q, sub) {
				continue
			}
			list = append(list, Candidate{Subtitle: sub, Score: scoring.Score(video, sub)})
		}
	}
	out.Found = len(list)
	return list, out
}

// usable drops candidates that can never be right: another language, or
// (when the provider says which episode it is for) another episode.
func usable(q provider.Query, s provider.Subtitle) bool {
	if !q.Language.Matches(s.Language) {
		return false
	}
	if q.MediaType == provider.Episode {
		if (s.Season != 0 || s.Episode != 0) && (s.Season != q.Season || s.Episode != q.Episode) {
			return false
		}
	}
	return true
}

// Download fetches a subtitle from the named provider.
func (s *Service) Download(ctx context.Context, providerName, id string) (*provider.File, error) {
	p, err := s.Provider(providerName)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	file, err := p.Download(ctx, id)
	s.metrics.downloaded(p.Name(), start, err)
	return file, err
}
