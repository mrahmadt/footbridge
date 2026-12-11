import Contacts
import Foundation

public enum ContactsOps {
    static let keys: [CNKeyDescriptor] = [
        CNContactIdentifierKey, CNContactGivenNameKey, CNContactFamilyNameKey, CNContactMiddleNameKey,
        CNContactNicknameKey, CNContactOrganizationNameKey, CNContactDepartmentNameKey, CNContactJobTitleKey,
        CNContactEmailAddressesKey, CNContactPhoneNumbersKey, CNContactPostalAddressesKey,
        CNContactUrlAddressesKey, CNContactBirthdayKey, CNContactTypeKey,
    ].map { $0 as CNKeyDescriptor } + [CNContactFormatter.descriptorForRequiredKeys(for: .fullName)]

    static func authorize() throws -> CNContactStore {
        switch CNContactStore.authorizationStatus(for: .contacts) {
        case .authorized: return CNContactStore()
        case .notDetermined: throw BridgeError("permission_not_requested", "Contacts access has not been granted yet. Grant it in Footbridge → Permissions.")
        case .denied: throw BridgeError("permission_denied", "Contacts access is denied. Allow Footbridge in System Settings → Privacy & Security → Contacts.")
        case .restricted: throw BridgeError("permission_restricted", "Contacts access is restricted on this Mac.")
        default:
            throw BridgeError("permission_denied", "Contacts access is unavailable.")
        }
    }

    public static func status() -> String {
        switch CNContactStore.authorizationStatus(for: .contacts) {
        case .authorized: return "authorized"
        case .notDetermined: return "not_determined"
        case .denied: return "denied"
        case .restricted: return "restricted"
        default: return "limited"
        }
    }

    public static func requestAccess() async -> String {
        _ = try? await CNContactStore().requestAccess(for: .contacts)
        return status()
    }

    static func encode(_ c: CNContact) -> JSONObject {
        let name = CNContactFormatter.string(from: c, style: .fullName) ?? ""
        return [
            "id": c.identifier,
            "display_name": name.isEmpty ? c.organizationName : name,
            "given_name": c.givenName.nilIfEmpty,
            "middle_name": c.middleName.nilIfEmpty,
            "family_name": c.familyName.nilIfEmpty,
            "nickname": c.nickname.nilIfEmpty,
            "organization": c.organizationName.nilIfEmpty,
            "department": c.departmentName.nilIfEmpty,
            "job_title": c.jobTitle.nilIfEmpty,
            "is_organization": c.contactType == .organization,
            "emails": c.emailAddresses.map { ["label": label($0.label), "value": String($0.value)] as JSONObject },
            "phones": c.phoneNumbers.map { ["label": label($0.label), "value": $0.value.stringValue] as JSONObject },
            "postal_addresses": c.postalAddresses.map { item -> JSONObject in
                let a = item.value
                return ["label": label(item.label), "street": a.street.nilIfEmpty, "city": a.city.nilIfEmpty,
                        "state": a.state.nilIfEmpty, "postal_code": a.postalCode.nilIfEmpty,
                        "country": a.country.nilIfEmpty, "iso_country_code": a.isoCountryCode.nilIfEmpty]
            },
            "urls": c.urlAddresses.map { ["label": label($0.label), "value": String($0.value)] as JSONObject },
            "birthday": c.birthday.flatMap { b -> String? in
                guard let m = b.month, let d = b.day else { return nil }
                if let y = b.year { return String(format: "%04d-%02d-%02d", y, m, d) }
                return String(format: "--%02d-%02d", m, d)
            },
        ]
    }

    static func label(_ raw: String?) -> String? {
        guard let raw, !raw.isEmpty else { return nil }
        return CNLabeledValue<NSString>.localizedString(forLabel: raw)
    }

    static func sort(_ a: [CNContact]) -> [CNContact] {
        a.sorted {
            let l = encode($0)["display_name"] as? String ?? ""
            let r = encode($1)["display_name"] as? String ?? ""
            let o = l.localizedStandardCompare(r)
            return o == .orderedSame ? $0.identifier < $1.identifier : o == .orderedAscending
        }
    }

    /// contacts.search {query, offset, limit}
    public static func search(_ p: Params) throws -> Any? {
        let store = try authorize()
        let query = try p.requiredString("query").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !query.isEmpty, query.count <= 256 else { throw BridgeError.invalid("query must be 1-256 characters") }
        let (offset, limit) = try p.page()
        var found: [String: CNContact] = [:]
        var predicates = [CNContact.predicateForContacts(matchingName: query)]
        if query.contains("@") { predicates.append(CNContact.predicateForContacts(matchingEmailAddress: query)) }
        if query.filter(\.isNumber).count >= 3 {
            predicates.append(CNContact.predicateForContacts(matching: CNPhoneNumber(stringValue: query)))
        }
        for predicate in predicates {
            for c in try fetch(store, predicate) { found[c.identifier] = c }
        }
        if let ids = try? p.strings("ids"), !ids.isEmpty {
            for c in try fetch(store, CNContact.predicateForContacts(withIdentifiers: ids)) { found[c.identifier] = c }
        }
        let (slice, more) = pageSlice(sort(Array(found.values)), offset: offset, limit: limit)
        return ["items": slice.map(encode), "has_more": more] as JSONObject
    }

    /// contacts.list {offset, limit, group_id?}
    public static func list(_ p: Params) throws -> Any? {
        let store = try authorize()
        let (offset, limit) = try p.page()
        let request = CNContactFetchRequest(keysToFetch: keys)
        request.sortOrder = .userDefault
        if let group = try p.string("group_id") {
            request.predicate = CNContact.predicateForContactsInGroup(withIdentifier: group)
        }
        var index = 0
        var items: [JSONObject] = []
        var more = false
        do {
            try store.enumerateContacts(with: request) { contact, stop in
                if index >= offset {
                    if items.count == limit { more = true; stop.pointee = true; return }
                    items.append(encode(contact))
                }
                index += 1
            }
        } catch {
            throw BridgeError("source_unavailable", "contacts could not be read")
        }
        return ["items": items, "has_more": more] as JSONObject
    }

    /// contacts.groups {}
    public static func groups(_ p: Params) throws -> Any? {
        let store = try authorize()
        let groups = (try? store.groups(matching: nil)) ?? []
        return ["items": groups.map { ["id": $0.identifier, "name": $0.name] as JSONObject }] as JSONObject
    }

    static let editableFields: Set<String> = [
        "given_name", "middle_name", "family_name", "nickname", "organization",
        "department", "job_title", "contact_type", "emails", "phones",
        "postal_addresses", "urls", "birthday",
    ]

    static func labeledStrings(_ values: [Params], field: String) throws -> [CNLabeledValue<NSString>] {
        try values.map { value in
            let raw = try value.requiredString("value")
            guard !raw.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, raw.count <= 2000 else {
                throw BridgeError.invalid("\(field) values must be 1-2000 characters")
            }
            return CNLabeledValue(label: try value.string("label"), value: raw as NSString)
        }
    }

    static func phoneNumbers(_ values: [Params]) throws -> [CNLabeledValue<CNPhoneNumber>] {
        try values.map { value in
            let raw = try value.requiredString("value")
            guard !raw.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, raw.count <= 2000 else {
                throw BridgeError.invalid("phone values must be 1-2000 characters")
            }
            return CNLabeledValue(label: try value.string("label"), value: CNPhoneNumber(stringValue: raw))
        }
    }

    static func postalAddresses(_ values: [Params]) throws -> [CNLabeledValue<CNPostalAddress>] {
        try values.map { value in
            let address = CNMutablePostalAddress()
            address.street = try value.string("street") ?? ""
            address.city = try value.string("city") ?? ""
            address.state = try value.string("state") ?? ""
            address.postalCode = try value.string("postal_code") ?? ""
            address.country = try value.string("country") ?? ""
            address.isoCountryCode = try value.string("iso_country_code") ?? ""
            let content = [address.street, address.city, address.state, address.postalCode, address.country]
            guard content.contains(where: { !$0.isEmpty }) else {
                throw BridgeError.invalid("postal_addresses entries need at least one address field")
            }
            return CNLabeledValue(label: try value.string("label"), value: address as CNPostalAddress)
        }
    }

    static func birthday(_ raw: String) throws -> DateComponents {
        let calendar = Calendar(identifier: .gregorian)
        let parts: [Substring]
        var components = DateComponents()
        components.calendar = calendar
        if raw.hasPrefix("--") {
            parts = raw.dropFirst(2).split(separator: "-", omittingEmptySubsequences: false)
            guard parts.count == 2, let month = Int(parts[0]), let day = Int(parts[1]) else {
                throw BridgeError.invalid("birthday must be YYYY-MM-DD or --MM-DD")
            }
            components.month = month
            components.day = day
        } else {
            parts = raw.split(separator: "-", omittingEmptySubsequences: false)
            guard parts.count == 3, let year = Int(parts[0]), let month = Int(parts[1]), let day = Int(parts[2]) else {
                throw BridgeError.invalid("birthday must be YYYY-MM-DD or --MM-DD")
            }
            components.year = year
            components.month = month
            components.day = day
        }
        var validation = DateComponents()
        validation.calendar = calendar
        validation.year = components.year ?? 2000
        validation.month = components.month
        validation.day = components.day
        guard let date = calendar.date(from: validation) else {
            throw BridgeError.invalid("birthday is not a valid Gregorian date")
        }
        let actual = calendar.dateComponents([.year, .month, .day], from: date)
        guard actual.year == validation.year, actual.month == components.month, actual.day == components.day else {
            throw BridgeError.invalid("birthday is not a valid Gregorian date")
        }
        return components
    }

    static func normalized(_ value: String) -> String {
        value.trimmingCharacters(in: .whitespacesAndNewlines)
            .folding(options: [.diacriticInsensitive, .caseInsensitive], locale: .current)
    }

    static func duplicateContacts(in store: CNContactStore, params: Params) throws -> [[String: String]] {
        var matches: [String: (name: String, fields: Set<String>)] = [:]
        let emails = try params.objects("emails").compactMap { try $0.string("value") }
        let phones = try params.objects("phones").compactMap { try $0.string("value") }
        for email in emails {
            let needle = normalized(email)
            for contact in try fetch(store, CNContact.predicateForContacts(matchingEmailAddress: email))
            where contact.emailAddresses.contains(where: { normalized(String($0.value)) == needle }) {
                var match = matches[contact.identifier] ?? (encode(contact)["display_name"] as? String ?? "", [])
                match.fields.insert("email")
                matches[contact.identifier] = match
            }
        }
        for phone in phones {
            let digits = phone.filter(\.isNumber)
            guard digits.count >= 3 else { continue }
            for contact in try fetch(store, CNContact.predicateForContacts(matching: CNPhoneNumber(stringValue: phone)))
            where contact.phoneNumbers.contains(where: { $0.value.stringValue.filter(\.isNumber) == digits }) {
                var match = matches[contact.identifier] ?? (encode(contact)["display_name"] as? String ?? "", [])
                match.fields.insert("phone")
                matches[contact.identifier] = match
            }
        }

        let given = try params.string("given_name") ?? ""
        let middle = try params.string("middle_name") ?? ""
        let family = try params.string("family_name") ?? ""
        let organization = try params.string("organization") ?? ""
        let hasName = ![given, middle, family, organization].allSatisfy { $0.isEmpty }
        if hasName {
            let query = [given, middle, family, organization].filter { !$0.isEmpty }.joined(separator: " ")
            for contact in try fetch(store, CNContact.predicateForContacts(matchingName: query)) {
                let same = normalized(contact.givenName) == normalized(given) &&
                    normalized(contact.middleName) == normalized(middle) &&
                    normalized(contact.familyName) == normalized(family) &&
                    normalized(contact.organizationName) == normalized(organization)
                guard same else { continue }
                var match = matches[contact.identifier] ?? (encode(contact)["display_name"] as? String ?? "", [])
                match.fields.insert("name")
                matches[contact.identifier] = match
            }
        }
        return matches.keys.sorted().map { id in
            let match = matches[id]!
            return ["id": id, "display_name": match.name, "matched_on": match.fields.sorted().joined(separator: ",")]
        }
    }

    static func applyFields(_ p: Params, to contact: CNMutableContact, create: Bool) throws {
        let clear = Set(try p.strings("clear"))
        guard clear.isSubset(of: editableFields.subtracting(["contact_type"])) else {
            throw BridgeError.invalid("clear contains an unsupported field")
        }
        func text(_ key: String, _ assign: (String) -> Void) throws {
            if clear.contains(key) {
                assign("")
            } else if p.has(key) {
                let value = try p.requiredString(key)
                guard !value.isEmpty else { throw BridgeError.invalid("\(key) must not be empty; use clear to remove it") }
                assign(value)
            } else if create {
                assign("")
            }
        }
        try text("given_name") { contact.givenName = $0 }
        try text("middle_name") { contact.middleName = $0 }
        try text("family_name") { contact.familyName = $0 }
        try text("nickname") { contact.nickname = $0 }
        try text("organization") { contact.organizationName = $0 }
        try text("department") { contact.departmentName = $0 }
        try text("job_title") { contact.jobTitle = $0 }

        if let rawType = try p.string("contact_type") {
            switch rawType {
            case "person": contact.contactType = .person
            case "organization": contact.contactType = .organization
            default: throw BridgeError.invalid("contact_type must be person or organization")
            }
        } else if create {
            contact.contactType = .person
        }
        if clear.contains("emails") { contact.emailAddresses = [] }
        else if p.has("emails") { contact.emailAddresses = try labeledStrings(p.objects("emails"), field: "email") }
        if clear.contains("phones") { contact.phoneNumbers = [] }
        else if p.has("phones") { contact.phoneNumbers = try phoneNumbers(p.objects("phones")) }
        if clear.contains("postal_addresses") { contact.postalAddresses = [] }
        else if p.has("postal_addresses") { contact.postalAddresses = try postalAddresses(p.objects("postal_addresses")) }
        if clear.contains("urls") { contact.urlAddresses = [] }
        else if p.has("urls") { contact.urlAddresses = try labeledStrings(p.objects("urls"), field: "url") }
        if clear.contains("birthday") {
            contact.birthday = nil
        } else if let value = try p.string("birthday") {
            contact.birthday = try birthday(value)
        }
    }

    static func group(_ store: CNContactStore, id: String) throws -> (CNGroup, CNContainer) {
        let predicate = CNGroup.predicateForGroups(withIdentifiers: [id])
        guard let group = try store.groups(matching: predicate).first,
              let container = try store.containers(matching: CNContainer.predicateForContainerOfGroup(withIdentifier: id)).first else {
            throw BridgeError.notFound("contact group")
        }
        return (group, container)
    }

    static func savedContact(_ store: CNContactStore, id: String) throws -> CNContact {
        guard let contact = try fetch(store, CNContact.predicateForContacts(withIdentifiers: [id])).first else {
            throw BridgeError.notFound("contact")
        }
        return contact
    }

    /// contacts.create {contact fields, allow_duplicate?, group_id?}
    public static func create(_ p: Params) throws -> Any? {
        let store = try authorize()
        let contact = CNMutableContact()
        try applyFields(p, to: contact, create: true)
        guard !contact.givenName.isEmpty || !contact.familyName.isEmpty || !contact.organizationName.isEmpty ||
                !contact.emailAddresses.isEmpty || !contact.phoneNumbers.isEmpty else {
            throw BridgeError.invalid("a contact needs a name, organization, email, or phone")
        }
        if try p.bool("allow_duplicate") != true {
            let duplicates = try duplicateContacts(in: store, params: p)
            if !duplicates.isEmpty {
                return ["created": false, "duplicate_contacts": duplicates] as JSONObject
            }
        }

        let request = CNSaveRequest()
        if let groupID = try p.string("group_id") {
            guard !groupID.isEmpty else { throw BridgeError.invalid("group_id must not be empty") }
            let (group, container) = try group(store, id: groupID)
            request.add(contact, toContainerWithIdentifier: container.identifier)
            request.addMember(contact, to: group)
        } else {
            request.add(contact, toContainerWithIdentifier: nil)
        }
        do {
            try store.execute(request)
        } catch {
            throw BridgeError("source_unavailable", "contact could not be saved")
        }
        return ["created": true, "contact": encode(try savedContact(store, id: contact.identifier))] as JSONObject
    }

    /// contacts.update {contact_id, fields, clear?}
    public static func update(_ p: Params) throws -> Any? {
        let store = try authorize()
        let id = try p.requiredString("contact_id")
        guard !id.isEmpty, id.count <= 500 else { throw BridgeError.invalid("contact_id must be 1-500 characters") }
        let current = try savedContact(store, id: id)
        guard let contact = current.mutableCopy() as? CNMutableContact else {
            throw BridgeError("source_unavailable", "contact could not be prepared for update")
        }
        let supplied = Set(p.raw.keys).intersection(editableFields).union(try p.strings("clear"))
        guard !supplied.isEmpty else { throw BridgeError.invalid("provide at least one contact field to update") }
        try applyFields(p, to: contact, create: false)
        let request = CNSaveRequest()
        request.update(contact)
        do {
            try store.execute(request)
        } catch {
            throw BridgeError("source_unavailable", "contact could not be updated")
        }
        return ["updated": true, "contact": encode(try savedContact(store, id: id))] as JSONObject
    }

    static func fetch(_ store: CNContactStore, _ predicate: NSPredicate) throws -> [CNContact] {
        do { return try store.unifiedContacts(matching: predicate, keysToFetch: keys) }
        catch { throw BridgeError("source_unavailable", "contacts could not be read") }
    }

    /// Resolves a phone or email handle to a display name (best-effort, for Messages).
    public static func resolver() -> ((String) -> String?)? {
        guard CNContactStore.authorizationStatus(for: .contacts) == .authorized else { return nil }
        let store = CNContactStore()
        var cache: [String: String?] = [:]
        return { handle in
            if let hit = cache[handle] { return hit }
            let predicate: NSPredicate = handle.contains("@")
                ? CNContact.predicateForContacts(matchingEmailAddress: handle)
                : CNContact.predicateForContacts(matching: CNPhoneNumber(stringValue: handle))
            let contact = try? store.unifiedContacts(matching: predicate, keysToFetch: keys).first
            let name = contact.map { CNContactFormatter.string(from: $0, style: .fullName) ?? $0.organizationName }
            cache[handle] = name ?? nil
            return name ?? nil
        }
    }
}

extension String {
    var nilIfEmpty: String? { isEmpty ? nil : self }
}
