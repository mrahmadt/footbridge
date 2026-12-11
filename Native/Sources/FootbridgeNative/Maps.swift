import Contacts
import CoreLocation
import Foundation
import MapKit

/// Apple Maps operations through MapKit. Every request goes to Apple's servers.
public enum MapsOps {
    /// Engine category names for MapKit categories available since macOS 10.15.
    static let baseCategories: [String: MKPointOfInterestCategory] = [
        "airport": .airport, "amusement_park": .amusementPark, "aquarium": .aquarium, "atm": .atm,
        "bakery": .bakery, "bank": .bank, "beach": .beach, "brewery": .brewery, "cafe": .cafe,
        "campground": .campground, "car_rental": .carRental, "ev_charger": .evCharger,
        "fire_station": .fireStation, "fitness_center": .fitnessCenter, "food_market": .foodMarket,
        "gas_station": .gasStation, "hospital": .hospital, "hotel": .hotel, "laundry": .laundry,
        "library": .library, "marina": .marina, "movie_theater": .movieTheater, "museum": .museum,
        "national_park": .nationalPark, "nightlife": .nightlife, "park": .park, "parking": .parking,
        "pharmacy": .pharmacy, "police": .police, "post_office": .postOffice,
        "public_transport": .publicTransport, "restaurant": .restaurant, "restroom": .restroom,
        "school": .school, "stadium": .stadium, "store": .store, "theater": .theater,
        "university": .university, "winery": .winery, "zoo": .zoo,
    ]

    @available(macOS 15, *)
    static let newerCategories: [String: MKPointOfInterestCategory] = [
        "animal_service": .animalService, "automotive_repair": .automotiveRepair, "baseball": .baseball,
        "basketball": .basketball, "beauty": .beauty, "bowling": .bowling, "castle": .castle,
        "convention_center": .conventionCenter, "distillery": .distillery, "fairground": .fairground,
        "fishing": .fishing, "fortress": .fortress, "go_kart": .goKart, "golf": .golf, "hiking": .hiking,
        "kayaking": .kayaking, "landmark": .landmark, "mailbox": .mailbox, "mini_golf": .miniGolf,
        "music_venue": .musicVenue, "national_monument": .nationalMonument, "planetarium": .planetarium,
        "rock_climbing": .rockClimbing, "rv_park": .rvPark, "skate_park": .skatePark, "skating": .skating,
        "skiing": .skiing, "soccer": .soccer, "spa": .spa, "surfing": .surfing, "swimming": .swimming,
        "tennis": .tennis, "volleyball": .volleyball,
    ]

    static func categories(_ names: [String]) throws -> [MKPointOfInterestCategory] {
        try names.map { name in
            if let category = baseCategories[name] { return category }
            if #available(macOS 15, *), let category = newerCategories[name] { return category }
            throw BridgeError.unsupported("this place category is not available on this version of macOS")
        }
    }

    /// Turns a MapKit category such as MKPOICategoryEVCharger into the engine's name, ev_charger.
    static func categoryName(_ category: MKPointOfInterestCategory) -> String {
        var name = category.rawValue
        for prefix in ["MKPOICategory", "MKPointOfInterestCategory"] where name.hasPrefix(prefix) {
            name = String(name.dropFirst(prefix.count))
            break
        }
        let chars = Array(name)
        var out = ""
        for (i, c) in chars.enumerated() {
            if c.isUppercase, i > 0,
               chars[i - 1].isLowercase || (i + 1 < chars.count && chars[i + 1].isLowercase && chars[i - 1].isUppercase) {
                out.append("_")
            }
            out.append(contentsOf: c.lowercased())
        }
        return out
    }

    // MARK: Operations

    /// maps.search {query, limit, near?, radius_meters?}
    public static func search(_ p: Params) async throws -> Any? {
        let request = MKLocalSearch.Request()
        request.naturalLanguageQuery = try p.requiredString("query")
        let limit = try p.int("limit") ?? 10
        var near: CLLocation?
        if let point = try p.object("near") {
            let center = try coordinate(point)
            let span = Double(try p.int("radius_meters") ?? 5000) * 2
            request.region = MKCoordinateRegion(center: center, latitudinalMeters: span, longitudinalMeters: span)
            near = CLLocation(latitude: center.latitude, longitude: center.longitude)
        }
        let items = try await mapItems(MKLocalSearch(request: request))
        return ["items": items.prefix(limit).map { place($0, from: near) }, "truncated": items.count > limit] as JSONObject
    }

    /// maps.nearby {latitude, longitude, radius_meters, limit, categories?}
    public static func nearby(_ p: Params) async throws -> Any? {
        let center = try coordinate(p)
        let radius = min(Double(try p.int("radius_meters") ?? 1000), MKLocalPointsOfInterestRequest.maxRadius)
        let limit = try p.int("limit") ?? 10
        let request = MKLocalPointsOfInterestRequest(center: center, radius: radius)
        let names = try p.strings("categories")
        if !names.isEmpty {
            request.pointOfInterestFilter = MKPointOfInterestFilter(including: try categories(names))
        }
        let origin = CLLocation(latitude: center.latitude, longitude: center.longitude)
        let places = try await mapItems(MKLocalSearch(request: request))
            .map { place($0, from: origin) }
            .sorted { ($0["distance_meters"] as? Double ?? 0) < ($1["distance_meters"] as? Double ?? 0) }
        return ["items": Array(places.prefix(limit)), "truncated": places.count > limit] as JSONObject
    }

    /// maps.directions {origin, destination, transport_type, departure_time?, arrival_time?, include_route_geometry}
    public static func directions(_ p: Params) async throws -> Any? {
        let trip = try await Trip(p, allowTransit: false)
        let response: MKDirections.Response
        do {
            response = try await MKDirections(request: trip.request).calculate()
        } catch {
            throw mapsError(error, notFound: "a route between these places")
        }
        guard let route = response.routes.first else { throw BridgeError.notFound("a route between these places") }
        let allSteps = route.steps.filter { !$0.instructions.isEmpty }
        var routeJSON: JSONObject = [
            "name": route.name.isEmpty ? nil : route.name,
            "distance_meters": route.distance.rounded(),
            "expected_travel_time_seconds": route.expectedTravelTime.rounded(),
            "advisory_notices": route.advisoryNotices,
            "steps": allSteps.prefix(maxSteps).map { step -> JSONObject in
                ["instructions": step.instructions, "distance_meters": step.distance.rounded(), "notice": step.notice]
            },
            "steps_truncated": allSteps.count > maxSteps,
        ]
        if try p.bool("include_route_geometry") == true {
            var coordinates = [CLLocationCoordinate2D](repeating: kCLLocationCoordinate2DInvalid, count: route.polyline.pointCount)
            route.polyline.getCoordinates(&coordinates, range: NSRange(location: 0, length: coordinates.count))
            let reduced = downsample(coordinates, max: maxGeometryPoints)
            routeJSON["geometry"] = reduced.map { [rounded($0.latitude), rounded($0.longitude)] }
            routeJSON["geometry_simplified"] = reduced.count < coordinates.count
        }
        let times = trip.times(travel: route.expectedTravelTime)
        return trip.json.merging([
            "route": routeJSON,
            "expected_departure_time": times.departure,
            "expected_arrival_time": times.arrival,
        ]) { $1 }
    }

    /// maps.travel_time {origin, destination, transport_type, departure_time?, arrival_time?}
    public static func travelTime(_ p: Params) async throws -> Any? {
        let trip = try await Trip(p, allowTransit: true)
        let eta: MKDirections.ETAResponse
        do {
            eta = try await MKDirections(request: trip.request).calculateETA()
        } catch {
            throw mapsError(error, notFound: "a route between these places")
        }
        return trip.json.merging([
            "expected_travel_time_seconds": eta.expectedTravelTime.rounded(),
            "distance_meters": eta.distance.rounded(),
            "expected_departure_time": eta.expectedDepartureDate,
            "expected_arrival_time": eta.expectedArrivalDate,
        ]) { $1 }
    }

    /// maps.address {latitude, longitude}
    public static func address(_ p: Params) async throws -> Any? {
        let point = try coordinate(p)
        let location = CLLocation(latitude: point.latitude, longitude: point.longitude)
        let item: MKMapItem?
        do {
            if #available(macOS 26, *) {
                guard let request = MKReverseGeocodingRequest(location: location) else {
                    throw BridgeError.invalid("coordinates are not valid")
                }
                item = try await request.mapItems.first
            } else {
                item = try await CLGeocoder().reverseGeocodeLocation(location).first
                    .map { MKMapItem(placemark: MKPlacemark(placemark: $0)) }
            }
        } catch {
            throw mapsError(error, notFound: "an address at these coordinates")
        }
        guard let item else { throw BridgeError.notFound("an address at these coordinates") }
        return ["place": place(item, from: nil)] as JSONObject
    }

    // MARK: Helpers

    static let maxSteps = 300
    static let maxGeometryPoints = 1000

    static func coordinate(_ p: Params) throws -> CLLocationCoordinate2D {
        guard let latitude = try p.double("latitude"), let longitude = try p.double("longitude"),
              (-90...90).contains(latitude), (-180...180).contains(longitude) else {
            throw BridgeError.invalid("latitude and longitude are required")
        }
        return CLLocationCoordinate2D(latitude: latitude, longitude: longitude)
    }

    static func transport(_ name: String, allowTransit: Bool) throws -> MKDirectionsTransportType {
        switch name {
        case "automobile": return .automobile
        case "walking": return .walking
        case "transit" where allowTransit: return .transit
        default: throw BridgeError.invalid("unsupported transport_type")
        }
    }

    /// Keeps the first and last point and evenly spaced points between them.
    static func downsample<T>(_ points: [T], max: Int) -> [T] {
        guard points.count > max, max >= 2 else { return points }
        let step = Double(points.count - 1) / Double(max - 1)
        return (0..<max).map { points[Int((Double($0) * step).rounded())] }
    }

    static func rounded(_ degrees: Double) -> Double { (degrees * 1_000_000).rounded() / 1_000_000 }

    static func place(_ item: MKMapItem, from origin: CLLocation?) -> JSONObject {
        let location: CLLocation
        let address: String?
        if #available(macOS 26, *) {
            location = item.location
            address = item.address?.fullAddress
        } else {
            location = item.placemark.location
                ?? CLLocation(latitude: item.placemark.coordinate.latitude, longitude: item.placemark.coordinate.longitude)
            address = item.placemark.postalAddress.map { CNPostalAddressFormatter.string(from: $0, style: .mailingAddress) }
        }
        let oneLine = address?
            .split(whereSeparator: \.isNewline)
            .map { $0.split(whereSeparator: \.isWhitespace).joined(separator: " ") }
            .filter { !$0.isEmpty }
            .joined(separator: ", ")
        return [
            "name": item.name,
            "latitude": rounded(location.coordinate.latitude),
            "longitude": rounded(location.coordinate.longitude),
            "address": oneLine?.isEmpty == false ? oneLine : nil,
            "category": item.pointOfInterestCategory.map(categoryName),
            "phone": item.phoneNumber,
            "url": item.url?.absoluteString,
            "time_zone": item.timeZone?.identifier,
            "distance_meters": origin.map { location.distance(from: $0).rounded() },
        ]
    }

    static func mapItems(_ search: MKLocalSearch) async throws -> [MKMapItem] {
        do {
            return try await search.start().mapItems
        } catch let error as MKError where error.code == .placemarkNotFound {
            return []
        } catch {
            throw mapsError(error, notFound: "a matching place")
        }
    }

    /// Maps MapKit, Core Location, and network failures to bridge codes. Messages never echo the request.
    static func mapsError(_ error: Error, notFound: String) -> BridgeError {
        if let error = error as? BridgeError { return error }
        if let error = error as? MKError {
            switch error.code {
            case .loadingThrottled:
                return BridgeError("rate_limited", "Apple Maps is limiting requests from this Mac; try again shortly")
            case .placemarkNotFound, .directionsNotFound:
                return .notFound(notFound)
            case .serverFailure where (error as NSError).localizedFailureReason != nil:
                // Apple Maps reports an impossible trip as a server failure that carries a reason.
                return .notFound(notFound)
            default:
                return BridgeError("service_unavailable", "Apple Maps could not complete the request")
            }
        }
        if let error = error as? CLError {
            switch error.code {
            case .geocodeFoundNoResult, .geocodeFoundPartialResult: return .notFound(notFound)
            case .network: return BridgeError("service_unavailable", "Apple Maps could not be reached; check the network connection")
            default: return BridgeError("service_unavailable", "Apple Maps could not complete the request")
            }
        }
        if (error as NSError).domain == NSURLErrorDomain {
            return BridgeError("service_unavailable", "Apple Maps could not be reached; check the network connection")
        }
        return BridgeError("service_unavailable", "Apple Maps could not complete the request")
    }

    /// Resolves both ends of a trip and builds the shared directions request.
    struct Trip {
        let request = MKDirections.Request()
        var json: JSONObject = [:]
        let departure: Date?
        let arrival: Date?

        init(_ p: Params, allowTransit: Bool) async throws {
            let transportName = try p.string("transport_type") ?? "automobile"
            request.transportType = try transport(transportName, allowTransit: allowTransit)
            request.requestsAlternateRoutes = false
            departure = try p.date("departure_time")
            arrival = try p.date("arrival_time")
            if departure != nil, arrival != nil { throw BridgeError.invalid("use departure_time or arrival_time, not both") }
            if let departure { request.departureDate = departure }
            if let arrival { request.arrivalDate = arrival }
            guard let origin = try p.object("origin"), let destination = try p.object("destination") else {
                throw BridgeError.invalid("origin and destination are required")
            }
            let (source, sourceJSON) = try await Self.resolve(origin, "the origin")
            let (target, targetJSON) = try await Self.resolve(destination, "the destination")
            request.source = source
            request.destination = target
            json = ["origin": sourceJSON, "destination": targetJSON, "transport_type": transportName]
        }

        func times(travel: TimeInterval) -> (departure: Date, arrival: Date) {
            if let arrival { return (arrival.addingTimeInterval(-travel), arrival) }
            let start = departure ?? Date()
            return (start, start.addingTimeInterval(travel))
        }

        static func resolve(_ p: Params, _ what: String) async throws -> (MKMapItem, JSONObject) {
            if let address = try p.string("address") {
                let request = MKLocalSearch.Request()
                request.naturalLanguageQuery = address
                guard let item = try await mapItems(MKLocalSearch(request: request)).first else {
                    throw BridgeError.notFound("\(what) address")
                }
                return (item, place(item, from: nil))
            }
            let point = try coordinate(p)
            let item: MKMapItem
            if #available(macOS 26, *) {
                item = MKMapItem(location: CLLocation(latitude: point.latitude, longitude: point.longitude), address: nil)
            } else {
                item = MKMapItem(placemark: MKPlacemark(coordinate: point))
            }
            return (item, ["latitude": point.latitude, "longitude": point.longitude])
        }
    }
}
