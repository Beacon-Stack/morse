package v1

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/morse/internal/core/accounts"
	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/library"
	"github.com/beacon-stack/morse/internal/core/mediaprobe"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/release"
	"github.com/beacon-stack/morse/internal/core/scoring"
	"github.com/beacon-stack/morse/internal/core/search"
	"github.com/beacon-stack/morse/internal/core/subfile"
	"github.com/beacon-stack/morse/internal/events"
)

// SubtitleDeps is what the subtitle endpoints need.
type SubtitleDeps struct {
	Search *search.Service
	Prober *mediaprobe.Prober
	// MediaRoots are the folders file paths in requests must be inside.
	MediaRoots []string
	Bus        *events.Bus
	// Library, when set, is told about subtitles saved by hand so a
	// tracked video's records stay in step with its folder.
	Library *library.Service
	// Accounts, when set, registers the endpoints that enter, test and
	// remove a provider's account.
	Accounts *accounts.Service
}

// searchTimeout bounds one search across all providers and languages. It
// sits under the HTTP server's write timeout so the client gets an answer.
const searchTimeout = 45 * time.Second

// ── Providers ─────────────────────────────────────────────────────────────

type providerBody struct {
	Name           string   `json:"name" doc:"Identifier used in the API"`
	Label          string   `json:"label" doc:"Name shown to people"`
	MediaTypes     []string `json:"media_types" doc:"Kinds of video the provider carries"`
	RequiresKey    bool     `json:"requires_key" doc:"Whether the provider needs an account or API key"`
	Ready          bool     `json:"ready" doc:"False when the provider is left out of searches because something is missing"`
	NotReadyReason string   `json:"not_ready_reason,omitempty" doc:"What is missing, when ready is false"`
	Username       string   `json:"username,omitempty" doc:"The account in use, for providers that need one. The password is never returned."`
	ThrottledUntil string   `json:"throttled_until,omitempty" doc:"RFC3339 UTC time the provider asked Morse to wait until; absent when available"`
}

type providersOutput struct {
	Body []providerBody
}

// ── Search ────────────────────────────────────────────────────────────────

type searchInput struct {
	Body struct {
		MediaType string `json:"media_type" enum:"episode,movie" doc:"What kind of video this is"`
		Title     string `json:"title" minLength:"1" maxLength:"300" doc:"Series title for an episode, movie title for a movie"`
		Year      int    `json:"year,omitempty" minimum:"0" maximum:"2200" doc:"Year the series or movie first aired; 0 when unknown"`
		Season    int    `json:"season,omitempty" minimum:"0" maximum:"10000" doc:"Season number (episodes)"`
		Episode   int    `json:"episode,omitempty" minimum:"0" maximum:"100000" doc:"Episode number (episodes)"`
		IMDBID    string `json:"imdb_id,omitempty" maxLength:"32"`
		TMDBID    string `json:"tmdb_id,omitempty" maxLength:"32"`
		TVDBID    string `json:"tvdb_id,omitempty" maxLength:"32" doc:"TVDB series ID; lets providers find the exact show"`
		// ReleaseName and FilePath both feed release matching; either
		// is enough.
		ReleaseName     string   `json:"release_name,omitempty" maxLength:"500" doc:"Release name of the video, e.g. Show.S01E02.1080p.WEB.h264-GROUP. Defaults to the file name of file_path."`
		FilePath        string   `json:"file_path,omitempty" maxLength:"4096" doc:"Absolute path of the video inside a media folder. Optional for a search."`
		Languages       []string `json:"languages" minItems:"1" maxItems:"20" doc:"Languages wanted, most preferred first, e.g. [\"en\", \"pt-BR\"]"`
		HearingImpaired bool     `json:"hearing_impaired,omitempty" doc:"Prefer subtitles that also describe sounds"`
		Providers       []string `json:"providers,omitempty" maxItems:"20" doc:"Limit the search to these providers; empty searches all"`
	}
}

type candidateBody struct {
	Provider        string   `json:"provider"`
	ID              string   `json:"id" doc:"Subtitle ID at the provider; pass it to POST /download"`
	Language        string   `json:"language"`
	HearingImpaired bool     `json:"hearing_impaired"`
	Forced          bool     `json:"forced"`
	Title           string   `json:"title"`
	Year            int      `json:"year,omitempty"`
	Season          int      `json:"season,omitempty"`
	Episode         int      `json:"episode,omitempty"`
	Releases        []string `json:"releases" doc:"Releases the subtitle was made for, as the provider describes them"`
	DownloadCount   int      `json:"download_count"`
	PageURL         string   `json:"page_url,omitempty"`
	Score           int      `json:"score"`
	ScorePercent    int      `json:"score_percent" doc:"Score as a percentage of the best possible match"`
	Matches         []string `json:"matches" doc:"Which properties matched the video"`
}

type providerOutcomeBody struct {
	Name           string `json:"name"`
	Label          string `json:"label"`
	Status         string `json:"status" enum:"ok,skipped,throttled,error"`
	Found          int    `json:"found"`
	Detail         string `json:"detail,omitempty" doc:"Why the status is not ok"`
	ThrottledUntil string `json:"throttled_until,omitempty"`
}

type searchOutput struct {
	Body struct {
		Results   []candidateBody       `json:"results" doc:"Candidates, best match first"`
		Providers []providerOutcomeBody `json:"providers" doc:"How each provider's part of the search went"`
	}
}

// ── Download ──────────────────────────────────────────────────────────────

type downloadInput struct {
	Body struct {
		FilePath        string `json:"file_path" minLength:"1" maxLength:"4096" doc:"Absolute path of the video inside a media folder; the subtitle is saved beside it"`
		Provider        string `json:"provider" minLength:"1" maxLength:"64"`
		SubtitleID      string `json:"subtitle_id" minLength:"1" maxLength:"64" doc:"The id of a search result"`
		Language        string `json:"language" minLength:"1" maxLength:"35" doc:"Language of the subtitle; becomes part of the file name"`
		HearingImpaired bool   `json:"hearing_impaired,omitempty"`
		Forced          bool   `json:"forced,omitempty"`
		Overwrite       bool   `json:"overwrite,omitempty" doc:"Replace an existing subtitle file with the same name"`
	}
}

type downloadOutput struct {
	Body struct {
		Path     string `json:"path" doc:"Where the subtitle was saved"`
		Language string `json:"language"`
		Bytes    int    `json:"bytes"`
		Encoding string `json:"encoding" doc:"Text encoding of the download before it was converted to UTF-8"`
	}
}

// ── Existing subtitles ────────────────────────────────────────────────────

type existingInput struct {
	Path string `query:"path" required:"true" maxLength:"4096" doc:"Absolute path of the video inside a media folder"`
}

type embeddedBody struct {
	Index           int    `json:"index"`
	Language        string `json:"language" doc:"Empty when the track has no language tag"`
	Codec           string `json:"codec"`
	Title           string `json:"title,omitempty"`
	Forced          bool   `json:"forced"`
	HearingImpaired bool   `json:"hearing_impaired"`
	Text            bool   `json:"text" doc:"False for image-based tracks such as PGS"`
}

type sidecarBody struct {
	Path            string `json:"path"`
	Language        string `json:"language" doc:"Empty when the file name has no language"`
	Forced          bool   `json:"forced"`
	HearingImpaired bool   `json:"hearing_impaired"`
}

type existingOutput struct {
	Body struct {
		Path             string         `json:"path" doc:"The video's resolved path"`
		Embedded         []embeddedBody `json:"embedded" doc:"Subtitle tracks inside the video file"`
		EmbeddedScanned  bool           `json:"embedded_scanned" doc:"False when ffprobe is unavailable or could not read the file, so embedded is not known"`
		EmbeddedError    string         `json:"embedded_error,omitempty"`
		Files            []sidecarBody  `json:"files" doc:"Subtitle files beside the video"`
		LanguagesPresent []string       `json:"languages_present" doc:"Every language found, embedded or as a file"`
	}
}

// RegisterSubtitleRoutes registers provider listing, search, download and
// the existing-subtitles lookup.
func RegisterSubtitleRoutes(api huma.API, deps SubtitleDeps) {
	huma.Register(api, huma.Operation{
		OperationID: "list-providers",
		Method:      http.MethodGet,
		Path:        "/api/v1/providers",
		Summary:     "List subtitle providers",
		Tags:        []string{"Subtitles"},
	}, func(_ context.Context, _ *struct{}) (*providersOutput, error) {
		out := &providersOutput{Body: []providerBody{}}
		for _, p := range deps.Search.Providers() {
			b := providerBody{Name: p.Name(), Label: p.Label(), MediaTypes: []string{}}
			for _, m := range []provider.MediaType{provider.Episode, provider.Movie} {
				if p.Supports(m) {
					b.MediaTypes = append(b.MediaTypes, string(m))
				}
			}
			b.ThrottledUntil = formatTime(search.ThrottledUntil(p))
			b.Ready = true
			if wa, ok := p.(provider.WithAccount); ok {
				b.RequiresKey = true
				b.Ready, b.NotReadyReason = wa.Ready()
				b.Username, _ = wa.Account()
			}
			out.Body = append(out.Body, b)
		}
		return out, nil
	})

	if deps.Accounts != nil {
		registerAccountRoutes(api, deps.Accounts)
	}

	huma.Register(api, huma.Operation{
		OperationID: "search-subtitles",
		Method:      http.MethodPost,
		Path:        "/api/v1/search",
		Summary:     "Search providers for subtitles",
		Description: "Asks every provider for subtitles for one video and returns the candidates scored and sorted, best first. Nothing is downloaded or written.",
		Tags:        []string{"Subtitles"},
	}, func(ctx context.Context, in *searchInput) (*searchOutput, error) {
		b := in.Body
		mediaType := provider.MediaType(b.MediaType)
		if mediaType == provider.Episode && b.Episode <= 0 {
			return nil, huma.Error422UnprocessableEntity("An episode search needs season and episode numbers.")
		}
		langs, err := language.ParseList(b.Languages)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}

		releaseName := b.ReleaseName
		if b.FilePath != "" {
			videoPath, err := subfile.ResolveVideo(deps.MediaRoots, b.FilePath)
			if err != nil {
				return nil, pathError(err)
			}
			if releaseName == "" {
				releaseName = filepath.Base(videoPath)
			}
		}

		ctx, cancel := context.WithTimeout(ctx, searchTimeout)
		defer cancel()
		resp, err := deps.Search.Search(ctx, search.Request{
			Video: scoring.Video{
				Query: provider.Query{
					MediaType: mediaType, Title: b.Title, Year: b.Year,
					Season: b.Season, Episode: b.Episode,
					IMDBID: b.IMDBID, TMDBID: b.TMDBID, TVDBID: b.TVDBID,
				},
				Release:         release.Parse(releaseName),
				HearingImpaired: b.HearingImpaired,
			},
			Languages: langs,
			Providers: b.Providers,
		})
		if err != nil {
			if errors.Is(err, search.ErrUnknownProvider) {
				return nil, huma.Error422UnprocessableEntity(err.Error())
			}
			return nil, huma.Error400BadRequest(err.Error())
		}

		out := &searchOutput{}
		out.Body.Results = make([]candidateBody, 0, len(resp.Candidates))
		for _, c := range resp.Candidates {
			out.Body.Results = append(out.Body.Results, candidateBody{
				Provider: c.Provider, ID: c.ID, Language: c.Language.String(),
				HearingImpaired: c.HearingImpaired, Forced: c.Forced,
				Title: c.Title, Year: c.Year, Season: c.Season, Episode: c.Episode,
				Releases: nonNil(c.Releases), DownloadCount: c.DownloadCount, PageURL: c.PageURL,
				Score: c.Score.Score, ScorePercent: c.Score.Percent, Matches: nonNil(c.Score.Matches),
			})
		}
		out.Body.Providers = make([]providerOutcomeBody, 0, len(resp.Providers))
		for _, o := range resp.Providers {
			out.Body.Providers = append(out.Body.Providers, providerOutcomeBody{
				Name: o.Name, Label: o.Label, Status: o.Status, Found: o.Found,
				Detail: o.Detail, ThrottledUntil: formatTime(o.ThrottledUntil),
			})
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "download-subtitle",
		Method:      http.MethodPost,
		Path:        "/api/v1/download",
		Summary:     "Download a subtitle and save it beside the video",
		Description: "Fetches one search result from its provider, converts it to UTF-8 and writes it next to the video as <video name>.<language>[.hi][.forced].<ext>. The video must be inside a configured media folder.",
		Tags:        []string{"Subtitles"},
	}, func(ctx context.Context, in *downloadInput) (*downloadOutput, error) {
		b := in.Body
		lang, err := language.Parse(b.Language)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
		// Check the path before contacting the provider: a request that
		// cannot be saved should not spend a download.
		videoPath, err := subfile.ResolveVideo(deps.MediaRoots, b.FilePath)
		if err != nil {
			return nil, pathError(err)
		}
		opts := subfile.Options{
			Language: lang, HearingImpaired: b.HearingImpaired, Forced: b.Forced, Overwrite: b.Overwrite,
		}

		ctx, cancel := context.WithTimeout(ctx, searchTimeout)
		defer cancel()
		file, err := deps.Search.Download(ctx, b.Provider, b.SubtitleID)
		if err != nil {
			return nil, providerError(err)
		}
		saved, err := subfile.Save(videoPath, file.Name, file.Data, opts)
		if err != nil {
			switch {
			case errors.Is(err, subfile.ErrExists):
				return nil, huma.Error409Conflict("A subtitle file with that name already exists. Send \"overwrite\": true to replace it.")
			case errors.Is(err, subfile.ErrNotSubtitle):
				return nil, huma.Error502BadGateway("The provider's download was not a usable subtitle: " + err.Error())
			}
			return nil, huma.Error500InternalServerError("Could not save the subtitle file.", err)
		}

		if deps.Library != nil {
			// The file is saved either way; a failure here is repaired the
			// next time the video is synced with its folder.
			if err := deps.Library.RecordManualDownload(ctx, videoPath, library.Download{
				Path: saved.Path, Language: lang, Forced: b.Forced, HearingImpaired: b.HearingImpaired,
				Provider: b.Provider, ProviderSubtitleID: b.SubtitleID,
			}); err != nil {
				slog.Warn("subtitle saved but not recorded", "path", saved.Path, "error", err)
			}
		}

		if deps.Bus != nil {
			deps.Bus.Publish(ctx, events.Event{
				Type: events.TypeSubtitleDownloaded,
				Data: map[string]any{
					"path": saved.Path, "video_path": videoPath, "language": lang.String(),
					"provider": b.Provider, "subtitle_id": b.SubtitleID,
				},
			})
		}

		out := &downloadOutput{}
		out.Body.Path = saved.Path
		out.Body.Language = lang.String()
		out.Body.Bytes = saved.Bytes
		out.Body.Encoding = saved.Encoding
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-existing-subtitles",
		Method:      http.MethodGet,
		Path:        "/api/v1/media/subtitles",
		Summary:     "List the subtitles a video already has",
		Description: "Reports subtitle tracks embedded in the video (via ffprobe) and subtitle files beside it.",
		Tags:        []string{"Subtitles"},
	}, func(ctx context.Context, in *existingInput) (*existingOutput, error) {
		videoPath, err := subfile.ResolveVideo(deps.MediaRoots, in.Path)
		if err != nil {
			return nil, pathError(err)
		}
		out := &existingOutput{}
		out.Body.Path = videoPath
		out.Body.Embedded = []embeddedBody{}
		out.Body.Files = []sidecarBody{}
		present := map[string]bool{}
		order := []string{}
		note := func(c language.Code) {
			if c != "" && !present[c.String()] {
				present[c.String()] = true
				order = append(order, c.String())
			}
		}

		tracks, err := deps.Prober.Embedded(ctx, videoPath)
		switch {
		case err == nil:
			out.Body.EmbeddedScanned = true
			for _, t := range tracks {
				out.Body.Embedded = append(out.Body.Embedded, embeddedBody{
					Index: t.Index, Language: t.Language.String(), Codec: t.Codec, Title: t.Title,
					Forced: t.Forced, HearingImpaired: t.HearingImpaired, Text: t.Text,
				})
				note(t.Language)
			}
		case errors.Is(err, mediaprobe.ErrUnavailable):
			out.Body.EmbeddedError = "ffprobe is not installed, so tracks inside the video cannot be read."
		default:
			out.Body.EmbeddedError = err.Error()
		}

		files, err := mediaprobe.Sidecars(videoPath)
		if err != nil {
			return nil, huma.Error500InternalServerError("Could not read the video's folder.", err)
		}
		for _, f := range files {
			out.Body.Files = append(out.Body.Files, sidecarBody{
				Path: f.Path, Language: f.Language.String(), Forced: f.Forced, HearingImpaired: f.HearingImpaired,
			})
			note(f.Language)
		}
		out.Body.LanguagesPresent = order
		if out.Body.LanguagesPresent == nil {
			out.Body.LanguagesPresent = []string{}
		}
		return out, nil
	})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// pathError maps a file path problem to an HTTP error. The messages say
// what to fix without echoing filesystem details.
func pathError(err error) error {
	switch {
	case errors.Is(err, subfile.ErrOutsideRoots):
		return huma.Error403Forbidden("That path is not inside one of Morse's media folders (MORSE_MEDIA_ROOTS).")
	case errors.Is(err, subfile.ErrNotVideo):
		return huma.Error422UnprocessableEntity("That path is not a video file.")
	case errors.Is(err, os.ErrNotExist):
		return huma.Error404NotFound("Video file not found. Morse must see the library at the same path as the app that sent it.")
	}
	return huma.Error400BadRequest("Invalid file path.")
}

// providerError maps a provider failure to an HTTP error.
func providerError(err error) error {
	var throttled *provider.ThrottledError
	switch {
	case errors.Is(err, search.ErrUnknownProvider), errors.Is(err, provider.ErrInvalidID):
		return huma.Error422UnprocessableEntity(err.Error())
	case errors.Is(err, provider.ErrNotFound):
		return huma.Error404NotFound("The provider no longer has that subtitle. Search again.")
	case errors.As(err, &throttled):
		return huma.Error503ServiceUnavailable("The provider asked Morse to slow down. Try again after " + formatTime(throttled.Until) + ".")
	case errors.Is(err, context.DeadlineExceeded):
		return huma.Error504GatewayTimeout("The provider did not answer in time.")
	}
	return huma.Error502BadGateway("The provider could not be reached or returned an error.", err)
}
