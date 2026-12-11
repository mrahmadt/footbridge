import SwiftUI

struct ActivitySettings: View {
    @ObservedObject var model: AppModel
    @State private var clientFilter = ""
    @State private var confirmingClear = false

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 12) {
                Picker("Client", selection: $clientFilter) {
                    Text("All clients").tag("")
                    ForEach(model.clients) { client in
                        Text(client.name).tag(client.id)
                    }
                }
                .fixedSize()
                Spacer()
                Button("Refresh") { model.refreshActivity() }
                Button("Clear History…") { confirmingClear = true }
                    .disabled(model.activity.isEmpty || model.isMutating)
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)

            if entries.isEmpty {
                VStack(spacing: 8) {
                    Text("No activity")
                        .font(.title3.weight(.semibold))
                    Text("Tool requests from clients appear here with the client, tool, and outcome. Arguments and results are never recorded.")
                        .foregroundStyle(.secondary)
                        .multilineTextAlignment(.center)
                        .frame(maxWidth: 420)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                Table(entries) {
                    TableColumn("Time") { entry in
                        Text(entry.time.formatted(date: .abbreviated, time: .standard))
                            .monospacedDigit()
                    }
                    .width(min: 140, ideal: 170)
                    TableColumn("Client") { entry in
                        Text(clientName(entry.clientId))
                    }
                    .width(min: 100, ideal: 140)
                    TableColumn("Tool") { entry in
                        Text(entry.tool)
                            .font(.system(.body, design: .monospaced))
                    }
                    .width(min: 140, ideal: 200)
                    TableColumn("Outcome") { entry in
                        Text(outcomeLabel(entry.outcome))
                            .foregroundStyle(entry.outcome == "ok" ? Palette.grassGreen : Palette.oxideOrange)
                    }
                    .width(min: 100, ideal: 150)
                    TableColumn("Via") { entry in
                        Text(ClientFormatting.transportName(entry.via))
                            .foregroundStyle(.secondary)
                    }
                    .width(min: 80, ideal: 120)
                }
            }

            Text("History is kept on this Mac for 30 days.")
                .font(.caption)
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, 20)
                .padding(.vertical, 8)
        }
        .navigationTitle("Activity")
        .onAppear {
            model.activityVisible = true
            model.refreshActivity()
        }
        .onDisappear { model.activityVisible = false }
        .confirmationDialog("Clear activity history?", isPresented: $confirmingClear) {
            Button("Clear History", role: .destructive) { model.clearActivity() }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("This deletes the activity log on this Mac. Client last-used times are kept.")
        }
    }

    private var entries: [AuditEntry] {
        clientFilter.isEmpty ? model.activity : model.activity.filter { $0.clientId == clientFilter }
    }

    private func clientName(_ id: String) -> String {
        model.clients.first { $0.id == id }?.name ?? "Deleted client"
    }

    private func outcomeLabel(_ outcome: String) -> String {
        switch outcome {
        case "ok": "Succeeded"
        case "integration_disabled": "Integration not allowed"
        case "unauthorized": "Not authorized"
        case "invalid_input": "Invalid request"
        case "permission_required", "permission_denied": "macOS permission needed"
        case "timeout": "Timed out"
        case "outcome_unknown": "Outcome unknown"
        case "not_found": "Not found"
        case "unknown_tool": "Unknown tool"
        case "confirmation_required": "Needs confirmation"
        default: outcome.replacingOccurrences(of: "_", with: " ").capitalized
        }
    }
}
