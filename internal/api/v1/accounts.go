package v1

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/morse/internal/core/accounts"
	"github.com/beacon-stack/morse/internal/core/provider"
)

type providerNameInput struct {
	Name string `path:"name" maxLength:"64"`
}

type accountInput struct {
	Name string `path:"name" maxLength:"64"`
	Body struct {
		Username string `json:"username" minLength:"1" maxLength:"200"`
		Password string `json:"password" minLength:"1" maxLength:"500" doc:"Sent to the provider to sign in and stored so Morse can sign in again. Never returned by any endpoint."`
	}
}

type accountStatusBody struct {
	Provider       string `json:"provider"`
	Username       string `json:"username"`
	DailyDownloads int    `json:"daily_downloads,omitempty" doc:"Subtitles the account may download a day, when the provider says"`
	VIP            bool   `json:"vip"`
}

type accountOutput struct{ Body accountStatusBody }

// accountError maps an account problem to an HTTP error. Provider errors
// are passed on as text; the provider packages keep credentials out of
// their error messages.
func accountError(err error) error {
	var throttled *provider.ThrottledError
	switch {
	case errors.Is(err, accounts.ErrUnknownProvider):
		return huma.Error404NotFound("There is no provider with that name.")
	case errors.Is(err, accounts.ErrNoAccount):
		return huma.Error422UnprocessableEntity("That provider does not use an account.")
	case errors.Is(err, accounts.ErrInvalid):
		return huma.Error422UnprocessableEntity("A username and a password are required.")
	case errors.Is(err, provider.ErrBadCredentials):
		return huma.Error422UnprocessableEntity("The provider refused that username or password. Nothing was saved.")
	case errors.Is(err, provider.ErrNotReady):
		return huma.Error409Conflict(err.Error())
	case errors.As(err, &throttled):
		return huma.Error503ServiceUnavailable(err.Error())
	}
	return huma.Error502BadGateway("Could not sign in at the provider: " + err.Error())
}

func registerAccountRoutes(api huma.API, svc *accounts.Service) {
	tags := []string{"Subtitles"}
	status := func(name string, st provider.AccountStatus, username string) *accountOutput {
		return &accountOutput{Body: accountStatusBody{Provider: name, Username: username, DailyDownloads: st.DailyDownloads, VIP: st.VIP}}
	}

	huma.Register(api, huma.Operation{
		OperationID: "set-provider-account", Method: http.MethodPut, Path: "/api/v1/providers/{name}/account",
		Summary: "Enter a provider's account", Tags: tags,
		Description: "Signs in at the provider with the username and password and saves them only if the provider accepts them.",
	}, func(ctx context.Context, in *accountInput) (*accountOutput, error) {
		st, err := svc.Set(ctx, in.Name, in.Body.Username, in.Body.Password)
		if err != nil {
			return nil, accountError(err)
		}
		return status(in.Name, st, in.Body.Username), nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "test-provider-account", Method: http.MethodPost, Path: "/api/v1/providers/{name}/account/test",
		Summary: "Sign in with the saved account to check it still works", Tags: tags,
	}, func(ctx context.Context, in *providerNameInput) (*accountOutput, error) {
		st, err := svc.Test(ctx, in.Name)
		if err != nil {
			return nil, accountError(err)
		}
		return status(in.Name, st, svc.Username(in.Name)), nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "delete-provider-account", Method: http.MethodDelete, Path: "/api/v1/providers/{name}/account",
		Summary: "Forget a provider's account", Tags: tags,
	}, func(ctx context.Context, in *providerNameInput) (*struct{}, error) {
		if err := svc.Clear(ctx, in.Name); err != nil {
			return nil, accountError(err)
		}
		return nil, nil
	})
}
