import Contacts
import XCTest
@testable import FootbridgeNative

final class ContactsOpsTests: XCTestCase {
    func testBirthdayAcceptsYearlessLeapDayAndRejectsImpossibleDates() throws {
        XCTAssertNoThrow(try ContactsOps.birthday("--02-29"))
        XCTAssertNoThrow(try ContactsOps.birthday("2000-02-29"))
        XCTAssertThrowsError(try ContactsOps.birthday("--02-30"))
        XCTAssertThrowsError(try ContactsOps.birthday("2025-02-29"))
        XCTAssertThrowsError(try ContactsOps.birthday("02-29"))
    }

    func testUpdateChangesOnlySuppliedFieldsAndCanClearExplicitly() throws {
        let contact = CNMutableContact()
        contact.givenName = "Original"
        contact.familyName = "Name"
        contact.emailAddresses = [
            CNLabeledValue(label: CNLabelHome, value: "original@example.invalid" as NSString),
        ]

        try ContactsOps.applyFields(Params(["nickname": "New"]), to: contact, create: false)
        XCTAssertEqual(contact.givenName, "Original")
        XCTAssertEqual(contact.familyName, "Name")
        XCTAssertEqual(contact.nickname, "New")
        XCTAssertEqual(contact.emailAddresses.first?.value as String?, "original@example.invalid")

        try ContactsOps.applyFields(Params(["clear": ["emails", "family_name"]]), to: contact, create: false)
        XCTAssertTrue(contact.emailAddresses.isEmpty)
        XCTAssertEqual(contact.familyName, "")
    }

    func testContactFieldsDecodeAndValidateForCreation() throws {
        let contact = CNMutableContact()
        try ContactsOps.applyFields(
            Params([
                "given_name": "Test",
                "contact_type": "organization",
                "emails": [["label": "work", "value": "test@example.invalid"]],
                "postal_addresses": [["city": "Cupertino"]],
                "birthday": "--02-29",
            ]),
            to: contact,
            create: true
        )

        XCTAssertEqual(contact.givenName, "Test")
        XCTAssertEqual(contact.contactType, .organization)
        XCTAssertEqual(contact.emailAddresses.first?.value as String?, "test@example.invalid")
        XCTAssertEqual(contact.postalAddresses.first?.value.city, "Cupertino")
        XCTAssertEqual(contact.birthday?.month, 2)
        XCTAssertEqual(contact.birthday?.day, 29)

        XCTAssertThrowsError(try ContactsOps.applyFields(
            Params(["contact_type": "business"]),
            to: CNMutableContact(),
            create: true
        ))
    }
}
