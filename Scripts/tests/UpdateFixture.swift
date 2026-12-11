import AppKit
import Combine

// Runs the shipping update controller without starting Footbridge or any of its services.
@main
@MainActor
enum UpdateFixture {
    static func main() {
        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)
        let verifyChoices = CommandLine.arguments.contains("--verify-choices")
        if verifyChoices { UserDefaults.standard.set(false, forKey: "updates.automatic") }
        let updates = ReleaseUpdates()
        let expectRejection = CommandLine.arguments.contains("--expect-rejection")
        let observation = updates.$message.compactMap { $0 }.sink { message in
            print(message)
            fflush(stdout)
            if message.contains("ready to install") {
                if expectRejection { exit(1) }
                DispatchQueue.main.async { app.terminate(nil) }
            } else if expectRejection && updates.availableTag == nil {
                DispatchQueue.main.async { app.terminate(nil) }
            }
        }
        withExtendedLifetime(observation) {
            updates.start()
            if verifyChoices {
                precondition(updates.supportsInstallation && !updates.automatic)
                updates.setAutomatic(true)
                updates.setAutomaticallyInstalls(false)
                precondition(updates.automatic && !updates.automaticallyInstalls)
                updates.setAutomaticallyInstalls(true)
                precondition(updates.automaticallyInstalls)
                updates.setAutomatic(false)
                precondition(!updates.automatic)
                return
            }
            app.run()
        }
    }
}
