package integrations

import (
	"context"
	"strings"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

// Weather runs the owner's "Footbridge Weather" shortcut, so each Mac fetches
// its own weather through the Shortcuts weather actions.
const (
	weatherNote = " Uses the Footbridge Weather shortcut, which the owner adds in Footbridge Settings. " +
		"The city and country are sent to Apple to find the place and its weather. " +
		"Measurements use the units and number format set on the Mac, and times use the Mac's time zone."
	weatherShortcutSeconds = 60
	// The bridge also lists shortcuts before running one.
	weatherNativeTimeout = (weatherShortcutSeconds + 40) * time.Second
)

type weatherCurrentInput struct {
	City    string `json:"city" jsonschema:"City or town name, such as 'Riyadh' or 'Springfield'."`
	State   string `json:"state,omitempty" jsonschema:"Optional state, province, or region, to tell apart places with the same name, such as 'Illinois'."`
	Country string `json:"country" jsonschema:"Country name or code, such as 'Saudi Arabia', 'France', or 'US'. Required: without it, Apple may match a city with the same name in another country."`
}

type weatherForecastInput struct {
	City    string `json:"city" jsonschema:"City or town name, such as 'Riyadh' or 'Springfield'."`
	State   string `json:"state,omitempty" jsonschema:"Optional state, province, or region, to tell apart places with the same name, such as 'Illinois'."`
	Country string `json:"country" jsonschema:"Country name or code, such as 'Saudi Arabia', 'France', or 'US'. Required: without it, Apple may match a city with the same name in another country."`
	Type    string `json:"type,omitempty" jsonschema:"daily (default) for about 10 days, or hourly for about the next 24 hours."`
	Limit   int    `json:"limit,omitempty" jsonschema:"Maximum number of periods to return, earliest first (1-50). Defaults to every period Apple provides."`
}

func weatherPlace(city, state, country string) (map[string]any, error) {
	city, err := tools.RequireText("city", city, 200)
	if err != nil {
		return nil, err
	}
	country, err = tools.RequireText("country", country, 100)
	if err != nil {
		return nil, err
	}
	if err := tools.BoundText("state", state, 100); err != nil {
		return nil, err
	}
	params := map[string]any{"city": city, "country": country, "timeout_seconds": weatherShortcutSeconds}
	set(params, "state", strings.TrimSpace(state))
	return params, nil
}

func weatherTools(d *Deps) []*tools.Tool {
	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "weather_get_current", Integration: identity.Weather, Title: "Get current weather",
			Description: "Get the current weather for a city: condition, temperature, feels-like, today's high and low, humidity, wind, pressure, visibility, UV index, chance of precipitation, sunrise, sunset, and air quality where available. Returns the address Apple matched, so the place can be checked." + weatherNote,
			ReadOnly:    true, Idempotent: true, OpenWorld: true,
		}, func(ctx context.Context, _ tools.Call, in weatherCurrentInput) (any, error) {
			params, err := weatherPlace(in.City, in.State, in.Country)
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "weather.current", params, native.WithTimeout(weatherNativeTimeout))
		}),
		tools.New(tools.Spec{
			Name: "weather_get_forecast", Integration: identity.Weather, Title: "Get weather forecast",
			Description: "Get the daily or hourly weather forecast for a city. Daily periods include the condition, high and low, chance and amount of precipitation, humidity, wind, UV index, sunrise, and sunset, with date set to the calendar day at the place. Hourly periods include the condition, temperature, feels-like, chance of precipitation, humidity, wind, and UV index. Returns the address Apple matched, so the place can be checked." + weatherNote,
			ReadOnly:    true, Idempotent: true, OpenWorld: true,
			Enums: map[string][]string{"type": {"daily", "hourly"}},
		}, func(ctx context.Context, _ tools.Call, in weatherForecastInput) (any, error) {
			params, err := weatherPlace(in.City, in.State, in.Country)
			if err != nil {
				return nil, err
			}
			kind := in.Type
			if kind == "" {
				kind = "daily"
			}
			if kind != "daily" && kind != "hourly" {
				return nil, tools.Invalid("type must be daily or hourly")
			}
			params["type"] = kind
			if in.Limit != 0 {
				limit, err := tools.Limit(in.Limit, 0, 50)
				if err != nil {
					return nil, err
				}
				params["limit"] = limit
			}
			return d.call(ctx, "weather.forecast", params, native.WithTimeout(weatherNativeTimeout))
		}),
	}
}
