import Foundation
import IOKit.ps

/// Prevents idle system sleep while it is wanted and the Mac draws power from an adapter.
/// The display can still sleep, and closing the lid, choosing Sleep, or a low battery still
/// puts the Mac to sleep.
@MainActor
final class KeepAwake {
    private static weak var current: KeepAwake?

    var onPowerSourceChange: ((Bool) -> Void)?
    private(set) var isOnAdapterPower: Bool
    private var wanted = false
    private var activity: NSObjectProtocol?

    init() {
        isOnAdapterPower = Self.readAdapterPower()
        Self.current = self
        // Fires on the main run loop when the Mac switches between adapter and battery or UPS power.
        if let source = IOPSCreateLimitedPowerNotification({ _ in
            MainActor.assumeIsolated { KeepAwake.current?.powerSourceChanged() }
        }, nil)?.takeRetainedValue() {
            CFRunLoopAddSource(CFRunLoopGetMain(), source, .commonModes)
        }
    }

    func setWanted(_ wanted: Bool) {
        self.wanted = wanted
        apply()
    }

    private func powerSourceChanged() {
        let onAdapter = Self.readAdapterPower()
        guard onAdapter != isOnAdapterPower else { return }
        isOnAdapterPower = onAdapter
        apply()
        onPowerSourceChange?(onAdapter)
    }

    private func apply() {
        let holds = wanted && isOnAdapterPower
        if holds, activity == nil {
            activity = ProcessInfo.processInfo.beginActivity(
                options: .idleSystemSleepDisabled,
                reason: "Footbridge is keeping this Mac awake so MCP clients can reach it"
            )
        } else if !holds, let current = activity {
            ProcessInfo.processInfo.endActivity(current)
            activity = nil
        }
    }

    /// Fail closed so a power-source read error never keeps a Mac awake on battery.
    private static func readAdapterPower() -> Bool {
        guard let snapshot = IOPSCopyPowerSourcesInfo()?.takeRetainedValue(),
              let type = IOPSGetProvidingPowerSourceType(snapshot)?.takeUnretainedValue()
        else { return false }
        return (type as String) == kIOPMACPowerKey
    }
}
