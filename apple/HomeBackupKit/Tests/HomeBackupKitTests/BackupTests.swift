import XCTest
@testable import HomeBackupKit

final class BackupTests: XCTestCase {
    var client: HomeBackupClient!

    override func setUp() {
        let cfg = URLSessionConfiguration.ephemeral
        cfg.protocolClasses = [MockProtocol.self]
        client = HomeBackupClient(baseURL: URL(string: "https://server.local:8420")!, fingerprint: nil,
                                  token: "tok", configuration: cfg)
        MockProtocol.log = []
    }

    func testKnownAsksInBatchesAndKeepsOrder() async throws {
        let taken = Date(timeIntervalSince1970: 1_715_700_000)
        let originals = (0..<1500).map { OriginalInfo(name: "IMG_\($0).HEIC", size: Int64(1000 + $0), taken: taken) }
        MockProtocol.handler = { req, body in
            XCTAssertEqual(req.url?.path, "/api/v1/backup/known")
            let sent = try! JSONSerialization.jsonObject(with: body) as! [String: Any]
            let items = sent["items"] as! [[String: Any]]
            XCTAssertEqual(items.first?["taken"] as? String, "2024-05-14T15:20:00Z")
            // The server knows every original whose size is even.
            let known = items.map { item -> Any in
                let size = item["size"] as! Int
                return size % 2 == 0 ? ["sha256": "sha\(size)", "file": "\(size)"] : NSNull()
            }
            return .init(status: 200, body: try! JSONSerialization.data(withJSONObject: ["known": known]))
        }
        let known = try await client.known(originals)
        XCTAssertEqual(known.count, 1500)
        XCTAssertEqual(known[0], KnownOriginal(sha256: "sha1000", file: "1000"))
        XCTAssertNil(known[1])
        XCTAssertEqual(known[1498]?.sha256, "sha2498")
        XCTAssertEqual(MockProtocol.log, ["POST /api/v1/backup/known", "POST /api/v1/backup/known"])
    }

    func testHeld() async throws {
        MockProtocol.handler = { _, body in
            let sent = try! JSONSerialization.jsonObject(with: body) as! [String: [String]]
            XCTAssertEqual(sent["sha256"], ["a", "b", "c"]) // each asked once
            return .init(status: 200, body: Data(#"{"held":["a","c"],"missing":["b"]}"#.utf8))
        }
        let held = try await client.held(["c", "a", "b", "a"])
        XCTAssertEqual(held, ["a", "c"])
        let none = try await client.held([])
        XCTAssertTrue(none.isEmpty)
    }

    func testLedgerSaysWhatIsSafeToDelete() throws {
        var ledger = BackupLedger(uploaded: ["old"]) // remembered by an older app, never fingerprinted
        ledger.record("photo", .init(fingerprints: ["p"]))
        ledger.record("live", .init(fingerprints: ["l1", "l2"]))
        ledger.record("halfGone", .init(fingerprints: ["h1", "h2"]))
        ledger.record("edited", .init(fingerprints: ["e"], edited: true))
        ledger.record("matched", .init(fingerprints: ["m"], matched: true))
        let all = ["old", "photo", "live", "halfGone", "edited", "matched", "never"]

        XCTAssertTrue(ledger.isBackedUp("old"))
        XCTAssertTrue(ledger.isBackedUp("matched"))
        XCTAssertFalse(ledger.isBackedUp("never"))
        XCTAssertEqual(ledger.count, 6)
        XCTAssertEqual(Set(ledger.fingerprintsToCheck(among: all)), ["p", "l1", "l2", "h1", "h2"])

        // The server lost one half of a Live Photo, and the edited and the
        // matched photo are never offered, held or not.
        let held: Set<String> = ["p", "l1", "l2", "h1", "e", "m"]
        XCTAssertEqual(ledger.safeToDelete(among: all, held: held), ["photo", "live"])
        XCTAssertEqual(ledger.safeToDelete(among: all, held: []), [])

        // It survives being saved, and reads what an older version wrote.
        let saved = try JSONEncoder().encode(ledger)
        XCTAssertEqual(try JSONDecoder().decode(BackupLedger.self, from: saved), ledger)

        // The server no longer has one original of two photos (deleted
        // there): those are forgotten and will be backed up again.
        XCTAssertEqual(Set(ledger.allFingerprints), ["p", "l1", "l2", "h1", "h2", "e", "m"])
        XCTAssertEqual(ledger.forget(notHeld: ["p", "l1", "l2", "h1", "e"]), 2)
        XCTAssertFalse(ledger.isBackedUp("halfGone"))
        XCTAssertFalse(ledger.isBackedUp("matched"))
        XCTAssertTrue(ledger.isBackedUp("old")) // nothing to check it by
        XCTAssertTrue(ledger.isBackedUp("live"))
        ledger.removeAll()
        XCTAssertEqual(ledger.count, 0)
    }
}
