package v1

import (
	"context"
	"errors"
	"net/http"
	"os"

	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/library"
	"github.com/beacon-stack/morse/internal/core/profile"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/subfile"
)

// QueueWaker is the part of the wanted-queue worker the API uses.
type QueueWaker interface {
	// Wake makes the worker look at the queue now.
	Wake()
	// ProfilesChanged makes it rebuild every video's wanted list first.
	ProfilesChanged()
}

// TrackingDeps is what the tracking endpoints need: language profiles,
// tracked videos, the wanted queue, history and the blocklist.
type TrackingDeps struct {
	Profiles *profile.Service
	Library  *library.Service
	// Queue may be nil (tests that run the worker by hand).
	Queue QueueWaker
}

func (d TrackingDeps) wake() {
	if d.Queue != nil {
		d.Queue.Wake()
	}
}

func (d TrackingDeps) profilesChanged() {
	if d.Queue != nil {
		d.Queue.ProfilesChanged()
	}
}

// ── Language profiles ─────────────────────────────────────────────────────

type profileItemBody struct {
	Language        string `json:"language" minLength:"1" maxLength:"35" doc:"Language code or English name, e.g. en, pt-BR, French"`
	Forced          bool   `json:"forced,omitempty" doc:"Want the forced track (foreign dialogue only), tracked separately from the full subtitle"`
	HearingImpaired bool   `json:"hearing_impaired,omitempty" doc:"Prefer subtitles that also describe sounds; any subtitle in the language still counts"`
}

type profileInputBody struct {
	Name            string            `json:"name" minLength:"1" maxLength:"100"`
	IsDefault       bool              `json:"is_default,omitempty" doc:"Videos with no profile of their own follow the default. The first profile is always the default."`
	Items           []profileItemBody `json:"items" minItems:"1" maxItems:"20" doc:"Subtitles every video on this profile should have"`
	MinScoreEpisode int               `json:"min_score_episode,omitempty" minimum:"0" maximum:"100" default:"90" doc:"Lowest match percentage downloaded automatically for an episode"`
	MinScoreMovie   int               `json:"min_score_movie,omitempty" minimum:"0" maximum:"100" default:"70" doc:"Lowest match percentage downloaded automatically for a movie"`
	UpgradeAllowed  bool              `json:"upgrade_allowed,omitempty" default:"true" doc:"Stored for the upgrade feature, which is not built yet"`
	UpgradeDays     int               `json:"upgrade_days,omitempty" minimum:"0" maximum:"365" default:"7" doc:"Stored for the upgrade feature, which is not built yet"`
}

type profileBody struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	IsDefault       bool              `json:"is_default"`
	Items           []profileItemBody `json:"items"`
	MinScoreEpisode int               `json:"min_score_episode"`
	MinScoreMovie   int               `json:"min_score_movie"`
	UpgradeAllowed  bool              `json:"upgrade_allowed"`
	UpgradeDays     int               `json:"upgrade_days"`
	CreatedAt       string            `json:"created_at"`
	UpdatedAt       string            `json:"updated_at"`
}

func toProfileBody(p *profile.Profile) profileBody {
	b := profileBody{
		ID: p.ID, Name: p.Name, IsDefault: p.IsDefault, Items: make([]profileItemBody, 0, len(p.Items)),
		MinScoreEpisode: p.MinScoreEpisode, MinScoreMovie: p.MinScoreMovie,
		UpgradeAllowed: p.UpgradeAllowed, UpgradeDays: p.UpgradeDays,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
	for _, it := range p.Items {
		b.Items = append(b.Items, profileItemBody{Language: it.Language.String(), Forced: it.Forced, HearingImpaired: it.HearingImpaired})
	}
	return b
}

func (b profileInputBody) input() profile.Input {
	in := profile.Input{
		Name: b.Name, IsDefault: b.IsDefault,
		MinScoreEpisode: b.MinScoreEpisode, MinScoreMovie: b.MinScoreMovie,
		UpgradeAllowed: b.UpgradeAllowed, UpgradeDays: b.UpgradeDays,
	}
	for _, it := range b.Items {
		// The profile service parses and validates the language.
		in.Items = append(in.Items, profile.Item{Language: language.Code(it.Language), Forced: it.Forced, HearingImpaired: it.HearingImpaired})
	}
	return in
}

type profileOutput struct{ Body profileBody }
type profilesOutput struct{ Body []profileBody }
type profileIDInput struct {
	ID string `path:"id" maxLength:"64"`
}

func profileError(err error) error {
	switch {
	case errors.Is(err, profile.ErrNotFound):
		return huma.Error404NotFound("Language profile not found.")
	case errors.Is(err, profile.ErrInvalid):
		return huma.Error422UnprocessableEntity(err.Error())
	case errors.Is(err, profile.ErrNameTaken), errors.Is(err, profile.ErrIsDefault):
		return huma.Error409Conflict(err.Error())
	}
	return huma.Error500InternalServerError("Could not save the language profile.", err)
}

// ── Media ─────────────────────────────────────────────────────────────────

type sourceBody struct {
	Service string `json:"service,omitempty" maxLength:"64" doc:"The app asking, e.g. pilot or prism"`
	ID      string `json:"id,omitempty" maxLength:"128" doc:"The file's ID in that app"`
}

type requestInput struct {
	Body struct {
		MediaType    string     `json:"media_type" enum:"episode,movie"`
		FilePath     string     `json:"file_path" minLength:"1" maxLength:"4096" doc:"Absolute path of the video inside a media folder, as Morse sees it"`
		Source       sourceBody `json:"source,omitempty"`
		Title        string     `json:"title" minLength:"1" maxLength:"300" doc:"Series title for an episode, movie title for a movie"`
		Year         int        `json:"year,omitempty" minimum:"0" maximum:"2200"`
		Season       int        `json:"season,omitempty" minimum:"0" maximum:"10000"`
		Episode      int        `json:"episode,omitempty" minimum:"0" maximum:"100000"`
		EpisodeTitle string     `json:"episode_title,omitempty" maxLength:"300"`
		IMDBID       string     `json:"imdb_id,omitempty" maxLength:"32"`
		TMDBID       string     `json:"tmdb_id,omitempty" maxLength:"32"`
		TVDBID       string     `json:"tvdb_id,omitempty" maxLength:"32"`
		ReleaseName  string     `json:"release_name,omitempty" maxLength:"500" doc:"Release the file came from; defaults to the file name"`
		ReleaseGroup string     `json:"release_group,omitempty" maxLength:"100"`
		ProfileID    string     `json:"profile_id,omitempty" maxLength:"64" doc:"Language profile for this video. Omit to keep its current one; a new video follows the default profile."`
	}
}

type subtitleBody struct {
	ID                 string `json:"id"`
	Language           string `json:"language" doc:"Empty when the language is not known"`
	Forced             bool   `json:"forced"`
	HearingImpaired    bool   `json:"hearing_impaired"`
	Origin             string `json:"origin" enum:"downloaded,existing,embedded" doc:"downloaded: Morse wrote it. existing: a file found beside the video. embedded: a track inside the video."`
	Path               string `json:"path,omitempty"`
	Provider           string `json:"provider,omitempty"`
	ProviderSubtitleID string `json:"provider_subtitle_id,omitempty"`
	ReleaseName        string `json:"release_name,omitempty"`
	Score              int    `json:"score,omitempty" doc:"Match percentage when Morse picked it"`
	Codec              string `json:"codec,omitempty"`
	TextBased          bool   `json:"text_based" doc:"False for image tracks such as PGS, which do not count towards a wanted language"`
	CreatedAt          string `json:"created_at"`
}

type wantedBody struct {
	ID              string `json:"id"`
	MediaID         string `json:"media_id"`
	Language        string `json:"language"`
	Forced          bool   `json:"forced"`
	HearingImpaired bool   `json:"hearing_impaired"`
	State           string `json:"state" enum:"wanted,searching,failed,ignored"`
	Attempts        int    `json:"attempts" doc:"Searches so far that found nothing usable"`
	NextSearchAt    string `json:"next_search_at,omitempty"`
	LastSearchedAt  string `json:"last_searched_at,omitempty"`
	LastError       string `json:"last_error,omitempty" doc:"Why the last search did not end in a download"`
	// Set in the queue listing only.
	Title    string `json:"title,omitempty"`
	FileName string `json:"file_name,omitempty"`
}

type languageStateBody struct {
	Language        string `json:"language"`
	Forced          bool   `json:"forced"`
	HearingImpaired bool   `json:"hearing_impaired"`
	State           string `json:"state" enum:"present,wanted,searching,failed,ignored" doc:"present: the video has it. Anything else is the state of its wanted item."`
}

type profileRefBody struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type mediaBody struct {
	ID           string              `json:"id"`
	MediaType    string              `json:"media_type"`
	FilePath     string              `json:"file_path"`
	Source       sourceBody          `json:"source"`
	Title        string              `json:"title"`
	Year         int                 `json:"year,omitempty"`
	Season       int                 `json:"season"`
	Episode      int                 `json:"episode"`
	EpisodeTitle string              `json:"episode_title,omitempty"`
	IMDBID       string              `json:"imdb_id,omitempty"`
	TMDBID       string              `json:"tmdb_id,omitempty"`
	TVDBID       string              `json:"tvdb_id,omitempty"`
	ReleaseName  string              `json:"release_name,omitempty"`
	ReleaseGroup string              `json:"release_group,omitempty"`
	ProfileID    string              `json:"profile_id,omitempty" doc:"Profile assigned to this video; absent when it follows the default"`
	Profile      *profileRefBody     `json:"profile,omitempty" doc:"Profile in effect; absent when no language profile exists, in which case nothing is wanted"`
	Languages    []languageStateBody `json:"languages" doc:"One entry per language in the profile"`
	Subtitles    []subtitleBody      `json:"subtitles"`
	Wanted       []wantedBody        `json:"wanted"`
	LastProbedAt string              `json:"last_probed_at,omitempty" doc:"When the tracks inside the video were last read; absent when ffprobe is unavailable"`
	CreatedAt    string              `json:"created_at"`
	UpdatedAt    string              `json:"updated_at"`
}

func toWantedBody(w library.Wanted) wantedBody {
	return wantedBody{
		ID: w.ID, MediaID: w.MediaItemID, Language: w.Language.String(), Forced: w.Forced,
		HearingImpaired: w.HearingImpaired, State: w.State, Attempts: w.Attempts,
		NextSearchAt: w.NextSearchAt, LastSearchedAt: w.LastSearchedAt, LastError: w.LastError,
	}
}

func toMediaBody(d *library.Detail) mediaBody {
	b := mediaBody{
		ID: d.ID, MediaType: string(d.MediaType), FilePath: d.FilePath,
		Source: sourceBody{Service: d.SourceService, ID: d.SourceID},
		Title:  d.Title, Year: d.Year, Season: d.Season, Episode: d.Episode, EpisodeTitle: d.EpisodeTitle,
		IMDBID: d.IMDBID, TMDBID: d.TMDBID, TVDBID: d.TVDBID,
		ReleaseName: d.ReleaseName, ReleaseGroup: d.ReleaseGroup, ProfileID: d.ProfileID,
		Languages:    []languageStateBody{},
		Subtitles:    make([]subtitleBody, 0, len(d.Subtitles)),
		Wanted:       make([]wantedBody, 0, len(d.Wanted)),
		LastProbedAt: d.LastProbedAt, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}
	for _, s := range d.Subtitles {
		b.Subtitles = append(b.Subtitles, subtitleBody{
			ID: s.ID, Language: s.Language.String(), Forced: s.Forced, HearingImpaired: s.HearingImpaired,
			Origin: s.Origin, Path: s.Path, Provider: s.Provider, ProviderSubtitleID: s.ProviderSubtitleID,
			ReleaseName: s.ReleaseName, Score: s.Score, Codec: s.Codec, TextBased: s.TextBased, CreatedAt: s.CreatedAt,
		})
	}
	for _, w := range d.Wanted {
		b.Wanted = append(b.Wanted, toWantedBody(w))
	}
	if d.Profile != nil {
		b.Profile = &profileRefBody{ID: d.Profile.ID, Name: d.Profile.Name}
		for _, it := range d.Profile.Items {
			state := "present"
			for _, w := range d.Wanted {
				if w.Language == it.Language && w.Forced == it.Forced {
					state = w.State
					break
				}
			}
			b.Languages = append(b.Languages, languageStateBody{
				Language: it.Language.String(), Forced: it.Forced, HearingImpaired: it.HearingImpaired, State: state,
			})
		}
	}
	return b
}

type mediaOutput struct{ Body mediaBody }
type mediaListOutput struct{ Body []mediaBody }

type mediaIDInput struct {
	ID string `path:"id" maxLength:"64"`
}

type mediaListInput struct {
	Source string   `query:"source" maxLength:"64" doc:"Only videos this app asked for, e.g. pilot"`
	IDs    []string `query:"ids" maxItems:"500" doc:"With source: the files' IDs in that app, comma-separated"`
	Limit  int      `query:"limit" minimum:"1" maximum:"500" default:"100"`
	Offset int      `query:"offset" minimum:"0" default:"0"`
}

type mediaDeleteInput struct {
	ID          string `path:"id" maxLength:"64"`
	DeleteFiles bool   `query:"delete_files" doc:"Also remove the subtitle files Morse downloaded for this video. Files Morse did not write are never removed."`
}

type movedInput struct {
	Body struct {
		OldPath string `json:"old_path" minLength:"1" maxLength:"4096" doc:"Where the video was"`
		NewPath string `json:"new_path" minLength:"1" maxLength:"4096" doc:"Where the video is now; the file must already be there"`
	}
}

// ── Wanted, history, blocklist ────────────────────────────────────────────

type pageInput struct {
	Limit  int `query:"limit" minimum:"1" maximum:"500" default:"50"`
	Offset int `query:"offset" minimum:"0" default:"0"`
}

type wantedListOutput struct {
	Body struct {
		Items []wantedBody `json:"items"`
		Total int          `json:"total"`
	}
}

type wantedIDInput struct {
	ID string `path:"id" maxLength:"64"`
}

type wantedOutput struct{ Body wantedBody }

type historyInput struct {
	MediaID string `query:"media_id" maxLength:"64" doc:"Only entries for this video"`
	Limit   int    `query:"limit" minimum:"1" maximum:"500" default:"50"`
	Offset  int    `query:"offset" minimum:"0" default:"0"`
}

type historyBody struct {
	ID                 string `json:"id"`
	MediaID            string `json:"media_id,omitempty" doc:"Absent once the video is no longer tracked"`
	Action             string `json:"action" enum:"downloaded,failed,deleted,blocklisted"`
	Title              string `json:"title"`
	Language           string `json:"language,omitempty"`
	Provider           string `json:"provider,omitempty"`
	ProviderSubtitleID string `json:"provider_subtitle_id,omitempty"`
	Score              int    `json:"score,omitempty"`
	Detail             string `json:"detail,omitempty"`
	CreatedAt          string `json:"created_at"`
}

type historyOutput struct {
	Body struct {
		Items []historyBody `json:"items"`
		Total int           `json:"total"`
	}
}

type blockBody struct {
	ID                 string `json:"id"`
	MediaID            string `json:"media_id"`
	Title              string `json:"title"`
	Provider           string `json:"provider"`
	ProviderSubtitleID string `json:"provider_subtitle_id"`
	Language           string `json:"language,omitempty"`
	Reason             string `json:"reason,omitempty"`
	CreatedAt          string `json:"created_at"`
}

type blocklistOutput struct {
	Body struct {
		Items []blockBody `json:"items"`
		Total int         `json:"total"`
	}
}

type blockInput struct {
	Body struct {
		MediaID    string `json:"media_id" minLength:"1" maxLength:"64"`
		Provider   string `json:"provider" minLength:"1" maxLength:"64"`
		SubtitleID string `json:"subtitle_id" minLength:"1" maxLength:"64" doc:"The subtitle's ID at the provider"`
		Reason     string `json:"reason,omitempty" maxLength:"300" doc:"e.g. out of sync, wrong language"`
	}
}

type blockIDInput struct {
	ID string `path:"id" maxLength:"64"`
}

// trackingError maps a library failure to an HTTP error.
func trackingError(err error) error {
	switch {
	case errors.Is(err, library.ErrNotFound):
		return huma.Error404NotFound("Morse is not tracking that.")
	case errors.Is(err, library.ErrUnknownProfile):
		return huma.Error422UnprocessableEntity("That language profile does not exist.")
	case errors.Is(err, library.ErrInvalid):
		return huma.Error422UnprocessableEntity(err.Error())
	case errors.Is(err, subfile.ErrOutsideRoots), errors.Is(err, subfile.ErrNotVideo), errors.Is(err, os.ErrNotExist):
		return pathError(err)
	}
	return huma.Error500InternalServerError("Morse could not complete the request.", err)
}

// RegisterTrackingRoutes registers language profiles, tracked media, the
// wanted queue, history and the blocklist.
func RegisterTrackingRoutes(api huma.API, deps TrackingDeps) {
	registerProfileRoutes(api, deps)
	registerMediaRoutes(api, deps)
	registerQueueRoutes(api, deps)
}

func registerProfileRoutes(api huma.API, deps TrackingDeps) {
	tags := []string{"Language profiles"}

	huma.Register(api, huma.Operation{
		OperationID: "list-language-profiles", Method: http.MethodGet, Path: "/api/v1/language-profiles",
		Summary: "List language profiles", Tags: tags,
	}, func(ctx context.Context, _ *struct{}) (*profilesOutput, error) {
		list, err := deps.Profiles.List(ctx)
		if err != nil {
			return nil, profileError(err)
		}
		out := &profilesOutput{Body: make([]profileBody, 0, len(list))}
		for _, p := range list {
			out.Body = append(out.Body, toProfileBody(p))
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "create-language-profile", Method: http.MethodPost, Path: "/api/v1/language-profiles",
		Summary: "Create a language profile", Tags: tags, DefaultStatus: http.StatusCreated,
		Description: "Morse downloads nothing on its own until a language profile exists. The first profile becomes the default.",
	}, func(ctx context.Context, in *struct{ Body profileInputBody }) (*profileOutput, error) {
		p, err := deps.Profiles.Create(ctx, in.Body.input())
		if err != nil {
			return nil, profileError(err)
		}
		deps.profilesChanged()
		return &profileOutput{Body: toProfileBody(p)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-language-profile", Method: http.MethodGet, Path: "/api/v1/language-profiles/{id}",
		Summary: "Get a language profile", Tags: tags,
	}, func(ctx context.Context, in *profileIDInput) (*profileOutput, error) {
		p, err := deps.Profiles.Get(ctx, in.ID)
		if err != nil {
			return nil, profileError(err)
		}
		return &profileOutput{Body: toProfileBody(p)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-language-profile", Method: http.MethodPut, Path: "/api/v1/language-profiles/{id}",
		Summary: "Replace a language profile", Tags: tags,
		Description: "Every video following the profile has its wanted languages rebuilt. To change which profile is the default, set is_default on the new one.",
	}, func(ctx context.Context, in *struct {
		ID   string `path:"id" maxLength:"64"`
		Body profileInputBody
	}) (*profileOutput, error) {
		p, err := deps.Profiles.Update(ctx, in.ID, in.Body.input())
		if err != nil {
			return nil, profileError(err)
		}
		deps.profilesChanged()
		return &profileOutput{Body: toProfileBody(p)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "delete-language-profile", Method: http.MethodDelete, Path: "/api/v1/language-profiles/{id}",
		Summary: "Delete a language profile", Tags: tags,
		Description: "Videos that used it follow the default profile. The default can only be deleted when it is the last profile.",
	}, func(ctx context.Context, in *profileIDInput) (*struct{}, error) {
		if err := deps.Profiles.Delete(ctx, in.ID); err != nil {
			return nil, profileError(err)
		}
		deps.profilesChanged()
		return nil, nil
	})
}

func registerMediaRoutes(api huma.API, deps TrackingDeps) {
	tags := []string{"Media"}

	huma.Register(api, huma.Operation{
		OperationID: "request-subtitles", Method: http.MethodPost, Path: "/api/v1/requests",
		Summary: "Make sure a video has subtitles", Tags: tags, DefaultStatus: http.StatusAccepted,
		Description: "Starts tracking a video, or updates one already tracked; the file path is the key, so repeating a request is safe. " +
			"Morse reads the subtitles the video already has and queues a search for each language its profile still wants. " +
			"The search runs in the background: the response shows each language as present or wanted.",
	}, func(ctx context.Context, in *requestInput) (*mediaOutput, error) {
		b := in.Body
		d, _, err := deps.Library.Upsert(ctx, library.Request{
			MediaType: provider.MediaType(b.MediaType), FilePath: b.FilePath,
			SourceService: b.Source.Service, SourceID: b.Source.ID,
			Title: b.Title, Year: b.Year, Season: b.Season, Episode: b.Episode, EpisodeTitle: b.EpisodeTitle,
			IMDBID: b.IMDBID, TMDBID: b.TMDBID, TVDBID: b.TVDBID,
			ReleaseName: b.ReleaseName, ReleaseGroup: b.ReleaseGroup, ProfileID: b.ProfileID,
		})
		if err != nil {
			return nil, trackingError(err)
		}
		deps.wake()
		return &mediaOutput{Body: toMediaBody(d)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-media", Method: http.MethodGet, Path: "/api/v1/media",
		Summary: "List tracked videos and their subtitle state", Tags: tags,
	}, func(ctx context.Context, in *mediaListInput) (*mediaListOutput, error) {
		list, err := deps.Library.List(ctx, library.Filter{Source: in.Source, SourceIDs: in.IDs, Limit: in.Limit, Offset: in.Offset})
		if err != nil {
			return nil, trackingError(err)
		}
		out := &mediaListOutput{Body: make([]mediaBody, 0, len(list))}
		for _, d := range list {
			out.Body = append(out.Body, toMediaBody(d))
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-media", Method: http.MethodGet, Path: "/api/v1/media/{id}",
		Summary: "Get one tracked video", Tags: tags,
	}, func(ctx context.Context, in *mediaIDInput) (*mediaOutput, error) {
		d, err := deps.Library.Get(ctx, in.ID)
		if err != nil {
			return nil, trackingError(err)
		}
		return &mediaOutput{Body: toMediaBody(d)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "delete-media", Method: http.MethodDelete, Path: "/api/v1/media/{id}",
		Summary: "Stop tracking a video", Tags: tags,
	}, func(ctx context.Context, in *mediaDeleteInput) (*struct{}, error) {
		if err := deps.Library.Delete(ctx, in.ID, in.DeleteFiles); err != nil {
			return nil, trackingError(err)
		}
		return nil, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "media-moved", Method: http.MethodPost, Path: "/api/v1/media/moved",
		Summary: "Tell Morse a video was renamed or moved", Tags: tags,
		Description: "Call this after the video is at its new path. Morse renames the subtitle files beside it to match and never moves one over another file. Repeating the call is safe.",
	}, func(ctx context.Context, in *movedInput) (*mediaOutput, error) {
		d, err := deps.Library.Moved(ctx, in.Body.OldPath, in.Body.NewPath)
		if err != nil {
			return nil, trackingError(err)
		}
		deps.wake()
		return &mediaOutput{Body: toMediaBody(d)}, nil
	})
}

func registerQueueRoutes(api huma.API, deps TrackingDeps) {
	huma.Register(api, huma.Operation{
		OperationID: "list-wanted", Method: http.MethodGet, Path: "/api/v1/wanted",
		Summary: "List the wanted queue", Tags: []string{"Wanted"},
	}, func(ctx context.Context, in *pageInput) (*wantedListOutput, error) {
		list, total, err := deps.Library.WantedList(ctx, in.Limit, in.Offset)
		if err != nil {
			return nil, trackingError(err)
		}
		out := &wantedListOutput{}
		out.Body.Total = total
		out.Body.Items = make([]wantedBody, 0, len(list))
		for _, e := range list {
			b := toWantedBody(e.Wanted)
			b.Title, b.FileName = e.Title, e.FileName
			out.Body.Items = append(out.Body.Items, b)
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "search-wanted", Method: http.MethodPost, Path: "/api/v1/wanted/{id}/search",
		Summary: "Search for a wanted subtitle now", Tags: []string{"Wanted"}, DefaultStatus: http.StatusAccepted,
		Description: "Puts the item at the front of the queue, whatever its back-off. The search runs in the background.",
	}, func(ctx context.Context, in *wantedIDInput) (*wantedOutput, error) {
		w, err := deps.Library.SearchNow(ctx, in.ID)
		if err != nil {
			return nil, trackingError(err)
		}
		deps.wake()
		return &wantedOutput{Body: toWantedBody(*w)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-history", Method: http.MethodGet, Path: "/api/v1/history",
		Summary: "List what Morse has done", Tags: []string{"History"},
	}, func(ctx context.Context, in *historyInput) (*historyOutput, error) {
		list, total, err := deps.Library.History(ctx, in.MediaID, in.Limit, in.Offset)
		if err != nil {
			return nil, trackingError(err)
		}
		out := &historyOutput{}
		out.Body.Total = total
		out.Body.Items = make([]historyBody, 0, len(list))
		for _, e := range list {
			out.Body.Items = append(out.Body.Items, historyBody{
				ID: e.ID, MediaID: e.MediaItemID, Action: e.Action, Title: e.Title, Language: e.Language.String(),
				Provider: e.Provider, ProviderSubtitleID: e.ProviderSubtitleID, Score: e.Score,
				Detail: e.Detail, CreatedAt: e.CreatedAt,
			})
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-blocklist", Method: http.MethodGet, Path: "/api/v1/blocklist",
		Summary: "List blocklisted subtitles", Tags: []string{"Blocklist"},
	}, func(ctx context.Context, in *pageInput) (*blocklistOutput, error) {
		list, total, err := deps.Library.Blocklist(ctx, in.Limit, in.Offset)
		if err != nil {
			return nil, trackingError(err)
		}
		out := &blocklistOutput{}
		out.Body.Total = total
		out.Body.Items = make([]blockBody, 0, len(list))
		for _, e := range list {
			out.Body.Items = append(out.Body.Items, blockBody{
				ID: e.ID, MediaID: e.MediaItemID, Title: e.Title, Provider: e.Provider,
				ProviderSubtitleID: e.ProviderSubtitleID, Language: e.Language.String(),
				Reason: e.Reason, CreatedAt: e.CreatedAt,
			})
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "block-subtitle", Method: http.MethodPost, Path: "/api/v1/blocklist",
		Summary: "Never pick a subtitle again for a video", Tags: []string{"Blocklist"},
		Description: "If the subtitle is the one Morse downloaded for the video, that file is removed and the language is searched again.",
	}, func(ctx context.Context, in *blockInput) (*mediaOutput, error) {
		b := in.Body
		d, err := deps.Library.Block(ctx, b.MediaID, b.Provider, b.SubtitleID, b.Reason)
		if err != nil {
			return nil, trackingError(err)
		}
		deps.wake()
		return &mediaOutput{Body: toMediaBody(d)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "unblock-subtitle", Method: http.MethodDelete, Path: "/api/v1/blocklist/{id}",
		Summary: "Remove a blocklist entry", Tags: []string{"Blocklist"},
	}, func(ctx context.Context, in *blockIDInput) (*struct{}, error) {
		if err := deps.Library.Unblock(ctx, in.ID); err != nil {
			return nil, trackingError(err)
		}
		return nil, nil
	})
}
