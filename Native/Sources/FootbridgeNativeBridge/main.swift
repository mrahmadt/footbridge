import Foundation
import FootbridgeNative

typealias SyncOp = (Params) throws -> Any?

let syncOps: [String: SyncOp] = [
    "contacts.search": ContactsOps.search,
    "contacts.list": ContactsOps.list,
    "contacts.groups": ContactsOps.groups,
    "contacts.create": ContactsOps.create,
    "contacts.update": ContactsOps.update,
    "calendar.list_calendars": CalendarOps.listCalendars,
    "calendar.search_events": CalendarOps.searchEvents,
    "calendar.get_event": CalendarOps.getEvent,
    "calendar.create_event": CalendarOps.createEvent,
    "calendar.update_event": CalendarOps.updateEvent,
    "calendar.cancel_event": CalendarOps.cancelEvent,
    "calendar.busy_intervals": CalendarOps.busyIntervals,
    "calendar.open_event": CalendarOps.openEvent,
    "reminders.list_lists": RemindersOps.listLists,
    "reminders.create_list": RemindersOps.createList,
    "reminders.update_list": RemindersOps.updateList,
    "reminders.list_snapshot": RemindersOps.listSnapshot,
    "reminders.delete_list": RemindersOps.deleteList,
    "reminders.search": RemindersOps.search,
    "reminders.get": RemindersOps.get,
    "reminders.create": RemindersOps.create,
    "reminders.update": RemindersOps.update,
    "reminders.complete": RemindersOps.complete,
    "reminders.delete": RemindersOps.delete,
    "reminders.open": RemindersOps.open,
    "notes.list_accounts": NotesOps.listAccounts,
    "notes.list_folders": NotesOps.listFolders,
    "notes.search": NotesOps.search,
    "notes.read": NotesOps.read,
    "notes.create": NotesOps.create,
    "notes.update": NotesOps.update,
    "notes.delete": NotesOps.delete,
    "notes.restore": NotesOps.restore,
    "notes.open": NotesOps.open,
    "notes.get_attachment": NotesOps.getAttachment,
    "icloud_drive.list": ICloudDriveOps.list,
    "icloud_drive.search": ICloudDriveOps.search,
    "icloud_drive.metadata": ICloudDriveOps.metadata,
    "icloud_drive.read": ICloudDriveOps.read,
    "icloud_drive.download": ICloudDriveOps.download,
    "icloud_drive.resolve": ICloudDriveOps.resolveForDownload,
    "icloud_drive.check_destination": ICloudDriveOps.checkDestination,
    "icloud_drive.create_folder": ICloudDriveOps.createFolder,
    "icloud_drive.create_file": ICloudDriveOps.createFile,
    "icloud_drive.rename": ICloudDriveOps.renameItem,
    "icloud_drive.move": ICloudDriveOps.moveItem,
    "icloud_drive.copy": ICloudDriveOps.copyItem,
    "icloud_drive.trash": ICloudDriveOps.trashItem,
    "shortcuts.list": ShortcutsOps.list,
    "shortcuts.get": ShortcutsOps.get,
    "shortcuts.run": ShortcutsOps.run,
    "mail.accounts": MailOps.accounts,
    "mail.mailboxes": MailOps.mailboxes,
    "mail.search": MailOps.search,
    "mail.thread": MailOps.thread,
    "mail.get": MailOps.get,
    "mail.compose": MailOps.compose,
    "mail.mutate": MailOps.mutate,
    "mail.open": MailOps.open,
    "mail.since": MailOps.since,
    "mail.index_mailboxes": MailOps.indexMailboxes,
    "messages.search_chats": MessagesOps.searchChats,
    "messages.get_chat": MessagesOps.getChat,
    "messages.search_messages": MessagesOps.searchMessages,
    "messages.send": MessagesOps.send,
    "messages.since": MessagesOps.since,
    "whatsapp.status": WhatsAppOps.status,
    "whatsapp.search_chats": WhatsAppOps.searchChats,
    "whatsapp.get_chat": WhatsAppOps.getChat,
    "whatsapp.search_messages": WhatsAppOps.searchMessages,
    "whatsapp.get_unread": WhatsAppOps.getUnread,
    "whatsapp.since": WhatsAppOps.since,
    "whatsapp.transcribe": WhatsAppOps.transcribe,
    "whatsapp.get_attachment": WhatsAppOps.getAttachment,
    "whatsapp.send": WhatsAppSendOps.send,
    "whatsapp.send_status": WhatsAppSendOps.sendStatus,
    "permissions.status": PermissionsOps.status,
    "files.describe": FilesOps.describe,
    "weather.current": WeatherOps.current,
    "weather.forecast": WeatherOps.forecast,
]

typealias AsyncOp = (Params) async throws -> Any?

let asyncOps: [String: AsyncOp] = [
    "maps.search": MapsOps.search,
    "maps.nearby": MapsOps.nearby,
    "maps.directions": MapsOps.directions,
    "maps.travel_time": MapsOps.travelTime,
    "maps.address": MapsOps.address,
]

let maxRequest = 4 << 20

func emit(_ object: [String: Any]) {
    let data = (try? JSONSerialization.data(withJSONObject: object, options: [])) ??
        Data(#"{"ok":false,"error":{"code":"internal_error","message":"the result could not be encoded"}}"#.utf8)
    FileHandle.standardOutput.write(data)
    FileHandle.standardOutput.write(Data("\n".utf8))
}

func fail(_ error: BridgeError) {
    var e: [String: Any] = ["code": error.code, "message": error.message]
    if let details = error.details { e["details"] = jsonValue(details.mapValues { $0.value }) }
    emit(["ok": false, "error": e])
}

@main
struct FootbridgeNativeBridge {
    static func main() async {
        signal(SIGPIPE, SIG_IGN)
        if CommandLine.arguments.dropFirst().first == "--list-ops" {
            print((Array(syncOps.keys) + Array(asyncOps.keys) + ["permissions.request"]).sorted().joined(separator: "\n"))
            return
        }
        let input = (try? FileHandle.standardInput.read(upToCount: maxRequest + 1)) ?? Data()
        guard !input.isEmpty, input.count <= maxRequest,
              let request = try? JSONSerialization.jsonObject(with: input) as? [String: Any],
              let op = request["op"] as? String else {
            fail(BridgeError("invalid_input", "malformed bridge request"))
            return
        }
        let params = Params(request["params"] as? [String: Any] ?? [:])
        do {
            let result: Any?
            if op == "permissions.request" {
                result = try await PermissionsOps.request(params)
            } else if let handler = syncOps[op] {
                result = try handler(params)
            } else if let handler = asyncOps[op] {
                result = try await handler(params)
            } else {
                throw BridgeError("unsupported_operation", "unknown operation")
            }
            emit(["ok": true, "result": jsonValue(result)])
        } catch let error as BridgeError {
            fail(error)
        } catch {
            fail(BridgeError("internal_error", "the operation failed"))
        }
    }
}
