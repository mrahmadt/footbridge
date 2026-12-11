package integrations

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

// mapsCategories are Apple Maps point-of-interest categories. The bridge
// refuses categories that need a newer macOS than the one it runs on.
var mapsCategories = []string{
	"airport", "amusement_park", "aquarium", "atm", "bakery", "bank", "beach", "brewery", "cafe",
	"campground", "car_rental", "ev_charger", "fire_station", "fitness_center", "food_market",
	"gas_station", "hospital", "hotel", "laundry", "library", "marina", "movie_theater", "museum",
	"national_park", "nightlife", "park", "parking", "pharmacy", "police", "post_office",
	"public_transport", "restaurant", "restroom", "school", "stadium", "store", "theater",
	"university", "winery", "zoo",
	// macOS 15 and later.
	"animal_service", "automotive_repair", "baseball", "basketball", "beauty", "bowling", "castle",
	"convention_center", "distillery", "fairground", "fishing", "fortress", "go_kart", "golf",
	"hiking", "kayaking", "landmark", "mailbox", "mini_golf", "music_venue", "national_monument",
	"planetarium", "rock_climbing", "rv_park", "skate_park", "skating", "skiing", "soccer", "spa",
	"surfing", "swimming", "tennis", "volleyball",
}

const mapsNetworkNote = " Requests are sent to Apple Maps."

type mapsCoordinates struct {
	Latitude  float64 `json:"latitude" jsonschema:"Latitude in decimal degrees, from -90 to 90."`
	Longitude float64 `json:"longitude" jsonschema:"Longitude in decimal degrees, from -180 to 180."`
}

func (c mapsCoordinates) params(field string) (map[string]any, error) {
	if c.Latitude < -90 || c.Latitude > 90 {
		return nil, tools.Invalid("%s.latitude must be between -90 and 90", field)
	}
	if c.Longitude < -180 || c.Longitude > 180 {
		return nil, tools.Invalid("%s.longitude must be between -180 and 180", field)
	}
	return map[string]any{"latitude": c.Latitude, "longitude": c.Longitude}, nil
}

type mapsPlace struct {
	Address     string           `json:"address,omitempty" jsonschema:"A street address or place name, such as '1 Ferry Building, San Francisco' or 'Golden Gate Park'. Apple Maps' best match is used and returned."`
	Coordinates *mapsCoordinates `json:"coordinates,omitempty" jsonschema:"Exact coordinates, used instead of address."`
}

func (p mapsPlace) params(field string) (map[string]any, error) {
	hasAddress := strings.TrimSpace(p.Address) != ""
	if hasAddress == (p.Coordinates != nil) {
		return nil, tools.Invalid("%s needs exactly one of address or coordinates", field)
	}
	if p.Coordinates != nil {
		return p.Coordinates.params(field + ".coordinates")
	}
	address, err := tools.RequireText(field+".address", p.Address, 500)
	if err != nil {
		return nil, err
	}
	return map[string]any{"address": address}, nil
}

type mapsSearchInput struct {
	Query        string           `json:"query" jsonschema:"What to find: a place name, business, brand, kind of place such as 'coffee', or an address."`
	Near         *mapsCoordinates `json:"near,omitempty" jsonschema:"Optional point to prefer results around, such as the result of location_get_current. This biases results; places elsewhere can still appear."`
	RadiusMeters int              `json:"radius_meters,omitempty" jsonschema:"Size of the preferred area around near, in meters (100-100000, default 5000). Requires near."`
	Limit        int              `json:"limit,omitempty" jsonschema:"Maximum number of places to return (1-25, default 10)."`
}

type mapsNearbyInput struct {
	Center       mapsCoordinates `json:"center" jsonschema:"Point to search around, such as the result of location_get_current or maps_search_places."`
	Categories   []string        `json:"categories,omitempty" jsonschema:"Kinds of places to include; omit for every kind. Newer kinds, from animal_service onward in the list, need macOS 15 or later."`
	RadiusMeters int             `json:"radius_meters,omitempty" jsonschema:"Search radius in meters (1-2000, default 1000). Apple Maps limits this search to 2000 m; use maps_search_places for a wider area."`
	Limit        int             `json:"limit,omitempty" jsonschema:"Maximum number of places to return, nearest first (1-50, default 10)."`
}

type mapsDirectionsInput struct {
	Origin               mapsPlace `json:"origin" jsonschema:"Where the trip starts: an address or coordinates."`
	Destination          mapsPlace `json:"destination" jsonschema:"Where the trip ends: an address or coordinates."`
	TransportType        string    `json:"transport_type,omitempty" jsonschema:"automobile (default) or walking. Apple Maps doesn't provide step-by-step transit routes; use maps_get_travel_time for transit."`
	DepartureTime        string    `json:"departure_time,omitempty" jsonschema:"Optional time to leave, for traffic-aware estimates. A date and time; values without an offset use the Mac's time zone. Can't be combined with arrival_time."`
	ArrivalTime          string    `json:"arrival_time,omitempty" jsonschema:"Optional time to arrive by. Can't be combined with departure_time."`
	IncludeRouteGeometry bool      `json:"include_route_geometry,omitempty" jsonschema:"Also return the route's path as [latitude, longitude] points, reduced to at most 1000 points. Defaults to false."`
}

type mapsTravelTimeInput struct {
	Origin        mapsPlace `json:"origin" jsonschema:"Where the trip starts: an address or coordinates."`
	Destination   mapsPlace `json:"destination" jsonschema:"Where the trip ends: an address or coordinates."`
	TransportType string    `json:"transport_type,omitempty" jsonschema:"automobile (default), walking, or transit. Transit is available only where Apple Maps has transit data."`
	DepartureTime string    `json:"departure_time,omitempty" jsonschema:"Optional time to leave. A date and time; values without an offset use the Mac's time zone. Can't be combined with arrival_time."`
	ArrivalTime   string    `json:"arrival_time,omitempty" jsonschema:"Optional time to arrive by. Can't be combined with departure_time."`
}

type mapsAddressInput struct {
	Coordinates mapsCoordinates `json:"coordinates" jsonschema:"The point to describe."`
}

func (d *Deps) mapsTrip(origin, destination mapsPlace, transport, departure, arrival string) (map[string]any, error) {
	from, err := origin.params("origin")
	if err != nil {
		return nil, err
	}
	to, err := destination.params("destination")
	if err != nil {
		return nil, err
	}
	if departure != "" && arrival != "" {
		return nil, tools.Invalid("use departure_time or arrival_time, not both")
	}
	departure, err = d.instant("departure_time", departure)
	if err != nil {
		return nil, err
	}
	arrival, err = d.instant("arrival_time", arrival)
	if err != nil {
		return nil, err
	}
	if transport == "" {
		transport = "automobile"
	}
	params := map[string]any{"origin": from, "destination": to, "transport_type": transport}
	set(params, "departure_time", departure)
	set(params, "arrival_time", arrival)
	return params, nil
}

func mapsTools(d *Deps) []*tools.Tool {
	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "maps_search_places", Integration: identity.Maps, Title: "Search places",
			Description: "Find places, businesses, and addresses with Apple Maps. Returns names, coordinates, addresses, categories, phone numbers, and websites. Optionally prefer results near a point." + mapsNetworkNote,
			ReadOnly:    true, Idempotent: true, OpenWorld: true,
		}, func(ctx context.Context, _ tools.Call, in mapsSearchInput) (any, error) {
			query, err := tools.RequireText("query", in.Query, 500)
			if err != nil {
				return nil, err
			}
			limit, err := tools.Limit(in.Limit, 10, 25)
			if err != nil {
				return nil, err
			}
			params := map[string]any{"query": query, "limit": limit}
			if in.Near == nil {
				if in.RadiusMeters != 0 {
					return nil, tools.Invalid("radius_meters requires near")
				}
			} else {
				near, err := in.Near.params("near")
				if err != nil {
					return nil, err
				}
				radius := in.RadiusMeters
				if radius == 0 {
					radius = 5000
				}
				if radius < 100 || radius > 100_000 {
					return nil, tools.Invalid("radius_meters must be between 100 and 100000")
				}
				params["near"] = near
				params["radius_meters"] = radius
			}
			return d.call(ctx, "maps.search", params)
		}),
		tools.New(tools.Spec{
			Name: "maps_find_nearby_places", Integration: identity.Maps, Title: "Find nearby places",
			Description: "List points of interest of the chosen kinds within 2 km of a point, nearest first, with Apple Maps. For a wider area or a specific name, use maps_search_places." + mapsNetworkNote,
			ReadOnly:    true, Idempotent: true, OpenWorld: true,
			Enums: map[string][]string{"categories": mapsCategories},
		}, func(ctx context.Context, _ tools.Call, in mapsNearbyInput) (any, error) {
			params, err := in.Center.params("center")
			if err != nil {
				return nil, err
			}
			radius := in.RadiusMeters
			if radius == 0 {
				radius = 1000
			}
			if radius < 1 || radius > 2000 {
				return nil, tools.Invalid("radius_meters must be between 1 and 2000")
			}
			limit, err := tools.Limit(in.Limit, 10, 50)
			if err != nil {
				return nil, err
			}
			if len(in.Categories) > len(mapsCategories) {
				return nil, tools.Invalid("categories accepts at most %d entries", len(mapsCategories))
			}
			if err := checkClear(in.Categories, mapsCategories...); err != nil {
				return nil, tools.Invalid("categories contains an unknown category")
			}
			params["radius_meters"] = radius
			params["limit"] = limit
			set(params, "categories", in.Categories)
			return d.call(ctx, "maps.nearby", params)
		}),
		tools.New(tools.Spec{
			Name: "maps_get_directions", Integration: identity.Maps, Title: "Get directions",
			Description: "Get a driving or walking route between two places with Apple Maps: distance, expected travel time, departure and arrival times, and step-by-step instructions. Addresses are looked up for you, and the matched places are returned." + mapsNetworkNote,
			ReadOnly:    true, Idempotent: true, OpenWorld: true,
			Enums: map[string][]string{"transport_type": {"automobile", "walking"}},
		}, func(ctx context.Context, _ tools.Call, in mapsDirectionsInput) (any, error) {
			params, err := d.mapsTrip(in.Origin, in.Destination, in.TransportType, in.DepartureTime, in.ArrivalTime)
			if err != nil {
				return nil, err
			}
			params["include_route_geometry"] = in.IncludeRouteGeometry
			return d.call(ctx, "maps.directions", params, native.WithTimeout(30*time.Second))
		}),
		tools.New(tools.Spec{
			Name: "maps_get_travel_time", Integration: identity.Maps, Title: "Get travel time",
			Description: "Estimate travel time and distance between two places by car, on foot, or by public transit with Apple Maps, with expected departure and arrival times. Faster than maps_get_directions when the route itself isn't needed." + mapsNetworkNote,
			ReadOnly:    true, Idempotent: true, OpenWorld: true,
			Enums: map[string][]string{"transport_type": {"automobile", "walking", "transit"}},
		}, func(ctx context.Context, _ tools.Call, in mapsTravelTimeInput) (any, error) {
			params, err := d.mapsTrip(in.Origin, in.Destination, in.TransportType, in.DepartureTime, in.ArrivalTime)
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "maps.travel_time", params, native.WithTimeout(30*time.Second))
		}),
		tools.New(tools.Spec{
			Name: "maps_get_address", Integration: identity.Maps, Title: "Get address for coordinates",
			Description: "Look up the address and place name at a point with Apple Maps (reverse geocoding), for example to describe the result of location_get_current." + mapsNetworkNote,
			ReadOnly:    true, Idempotent: true, OpenWorld: true,
		}, func(ctx context.Context, _ tools.Call, in mapsAddressInput) (any, error) {
			params, err := in.Coordinates.params("coordinates")
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "maps.address", params)
		}),
	}
}

// minApproximateAccuracy is the coarsest accuracy, in meters, an approximate
// location may report. Core Location's reduced accuracy is about 5 km.
const minApproximateAccuracy = 1000

func locationTools(d *Deps) []*tools.Tool {
	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "location_get_current", Integration: identity.Location, Title: "Get current location",
			Description: "Get this Mac's current location from Location Services: latitude, longitude, accuracy in meters, and when it was measured. " +
				"The Mac's owner sets each client to precise or approximate location, and precision says which was used. Approximate locations are accurate to about 5 km, can be up to 20 minutes old, and have no altitude. " +
				"Use maps_get_address to turn the location into an address.",
			ReadOnly: true,
		}, func(ctx context.Context, call tools.Call, _ struct{}) (any, error) {
			if d.CurrentLocation == nil {
				return nil, &tools.Error{Code: tools.CodeAppNotRunning, Message: "the Footbridge app is not connected, so the location can't be read", Retryable: true}
			}
			precision := call.Client.EffectiveLocationPrecision()
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			fix, err := d.CurrentLocation(ctx, precision)
			if err != nil {
				return nil, err
			}
			return checkedLocation(fix, precision)
		}),
	}
}

// checkedLocation refuses a fix that doesn't match the client's precision, so
// a precise position never reaches a client set to approximate.
func checkedLocation(fix map[string]json.RawMessage, precision identity.LocationPrecision) (map[string]json.RawMessage, error) {
	refuse := &tools.Error{Code: tools.CodeInternal, Message: "the location was not reported at the precision set for this client"}
	var reported identity.LocationPrecision
	if err := json.Unmarshal(fix["precision"], &reported); err != nil || reported != precision {
		return nil, refuse
	}
	if precision == identity.LocationApproximate {
		var accuracy float64
		if err := json.Unmarshal(fix["horizontal_accuracy_meters"], &accuracy); err != nil || accuracy < minApproximateAccuracy {
			return nil, refuse
		}
		delete(fix, "altitude_meters")
		delete(fix, "vertical_accuracy_meters")
	}
	return fix, nil
}
