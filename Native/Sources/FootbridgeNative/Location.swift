import CoreLocation
import Foundation

/// Location Services through Core Location. Location Services authorizes the
/// Footbridge app, not helper processes it starts, so the app runs these when
/// the engine asks for a location; Footbridge requests access in Settings › Permissions.
public enum LocationOps {
    static let fixTimeout: TimeInterval = 20

    /// One location fix. Approximate uses Core Location's reduced accuracy: the
    /// location an app gets when precise location isn't allowed, about 5 km.
    @MainActor
    public static func current(approximate: Bool) async throws -> LocationFix {
        let enabled = await Task.detached { CLLocationManager.locationServicesEnabled() }.value
        guard enabled else {
            throw BridgeError("permission_denied", "Location Services is turned off. Turn it on in System Settings → Privacy & Security → Location Services.")
        }
        let accuracy = approximate ? kCLLocationAccuracyReduced : kCLLocationAccuracyBest
        let fix = try await OneShotLocation().run(accuracy: accuracy, timeout: fixTimeout)
        return LocationFix(fix, approximate: approximate)
    }

    static func authorizationError(_ status: CLAuthorizationStatus) -> BridgeError? {
        switch status {
        case .authorizedAlways, .authorizedWhenInUse: return nil
        case .notDetermined:
            return BridgeError("permission_not_requested", "Location access has not been granted yet. Grant it in Footbridge → Permissions.")
        case .denied:
            return BridgeError("permission_denied", "Location access is denied. Allow Footbridge in System Settings → Privacy & Security → Location Services.")
        case .restricted:
            return BridgeError("permission_restricted", "Location access is restricted on this Mac.")
        @unknown default:
            return BridgeError("permission_denied", "Location access is unavailable.")
        }
    }
}

/// The result of location_get_current. Altitude is included only when Core Location reports it.
public struct LocationFix: Encodable, Equatable {
    public let latitude: Double
    public let longitude: Double
    public let horizontalAccuracyMeters: Double
    public let altitudeMeters: Double?
    public let verticalAccuracyMeters: Double?
    public let timestamp: String
    public let precision: String

    enum CodingKeys: String, CodingKey {
        case latitude, longitude, timestamp, precision
        case horizontalAccuracyMeters = "horizontal_accuracy_meters"
        case altitudeMeters = "altitude_meters"
        case verticalAccuracyMeters = "vertical_accuracy_meters"
    }

    public init(_ fix: CLLocation, approximate: Bool) {
        latitude = fix.coordinate.latitude
        longitude = fix.coordinate.longitude
        horizontalAccuracyMeters = fix.horizontalAccuracy.rounded()
        precision = approximate ? "approximate" : "precise"
        let hasAltitude = !approximate && fix.verticalAccuracy > 0
        altitudeMeters = hasAltitude ? fix.altitude.rounded() : nil
        verticalAccuracyMeters = hasAltitude ? fix.verticalAccuracy.rounded() : nil
        timestamp = ISO.string(fix.timestamp)
    }
}

/// Waits for the authorization state, then asks for a single location.
@MainActor
final class OneShotLocation: NSObject, CLLocationManagerDelegate {
    private var manager: CLLocationManager?
    private var continuation: CheckedContinuation<CLLocation, Error>?
    private var requested = false
    private var timer: Task<Void, Never>?

    func run(accuracy: CLLocationAccuracy, timeout: TimeInterval) async throws -> CLLocation {
        try await withCheckedThrowingContinuation { continuation in
            self.continuation = continuation
            let manager = CLLocationManager()
            manager.desiredAccuracy = accuracy
            manager.delegate = self
            self.manager = manager
            // The delegate normally reports the authorization state at once; this covers a missing callback.
            timer = Task { @MainActor in
                try? await Task.sleep(nanoseconds: 2_000_000_000)
                guard !Task.isCancelled else { return }
                self.evaluate()
                try? await Task.sleep(nanoseconds: UInt64(timeout * 1_000_000_000))
                guard !Task.isCancelled else { return }
                self.finish(.failure(BridgeError("timeout", "Location Services did not return a location in time")))
            }
        }
    }

    private func evaluate() {
        guard continuation != nil, !requested, let manager else { return }
        if let error = LocationOps.authorizationError(manager.authorizationStatus) {
            finish(.failure(error))
            return
        }
        requested = true
        manager.requestLocation()
    }

    private func finish(_ result: Result<CLLocation, Error>) {
        guard let continuation else { return }
        self.continuation = nil
        timer?.cancel()
        manager?.delegate = nil
        manager?.stopUpdatingLocation()
        manager = nil
        continuation.resume(with: result)
    }

    nonisolated func locationManagerDidChangeAuthorization(_ manager: CLLocationManager) {
        Task { @MainActor in self.evaluate() }
    }

    nonisolated func locationManager(_ manager: CLLocationManager, didUpdateLocations locations: [CLLocation]) {
        guard let fix = locations.last else { return }
        Task { @MainActor in self.finish(.success(fix)) }
    }

    nonisolated func locationManager(_ manager: CLLocationManager, didFailWithError error: Error) {
        let failure: BridgeError
        switch (error as? CLError)?.code {
        case .denied?:
            failure = LocationOps.authorizationError(.denied)!
        case .locationUnknown?:
            failure = BridgeError("service_unavailable", "Location Services could not determine this Mac's location right now")
        default:
            failure = BridgeError("service_unavailable", "Location Services could not provide a location")
        }
        Task { @MainActor in self.finish(.failure(failure)) }
    }
}
