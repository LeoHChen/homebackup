import Foundation

/// One original of a photo as the phone can describe it without reading
/// it: its file name, size, and when the photo was taken.
public struct OriginalInfo: Codable, Sendable, Hashable {
    public var name: String
    public var size: Int64
    public var taken: Date

    public init(name: String, size: Int64, taken: Date) {
        self.name = name
        self.size = size
        self.taken = taken
    }
}

/// A file on the server that is the original asked about.
public struct KnownOriginal: Codable, Sendable, Hashable {
    public var sha256: String
    /// The file's ID on the server.
    public var file: String
}

extension HomeBackupClient {
    /// Asks which originals the server has already, going by name, size,
    /// and capture time. The answer has one entry per original, nil where
    /// the server has no such file. It spares fetching an original from
    /// iCloud only to learn that it is backed up.
    public func known(_ originals: [OriginalInfo]) async throws -> [KnownOriginal?] {
        struct Body: Encodable { var items: [OriginalInfo] }
        struct Reply: Decodable { var known: [KnownOriginal?] }
        var out: [KnownOriginal?] = []
        for start in stride(from: 0, to: originals.count, by: 1000) {
            let part = Array(originals[start..<min(start + 1000, originals.count)])
            let r: Reply = try await send("POST", "backup/known", body: Body(items: part))
            guard r.known.count == part.count else { throw URLError(.badServerResponse) }
            out += r.known
        }
        return out
    }

    /// Returns which of the fingerprints (SHA-256, lowercase hex) the
    /// server holds right now: in a place that keeps its files, with the
    /// file on its disk at full size.
    public func held(_ fingerprints: [String]) async throws -> Set<String> {
        struct Body: Encodable { var sha256: [String] }
        struct Reply: Decodable { var held: [String] }
        var out = Set<String>()
        let unique = Array(Set(fingerprints)).sorted()
        for start in stride(from: 0, to: unique.count, by: 1000) {
            let part = Array(unique[start..<min(start + 1000, unique.count)])
            let r: Reply = try await send("POST", "backup/check", body: Body(sha256: part))
            out.formUnion(r.held)
        }
        return out
    }
}

/// What this phone knows about the backup of each of its photos, by the
/// photo library's identifier.
public struct BackupLedger: Codable, Sendable, Equatable {
    public struct Entry: Codable, Sendable, Equatable {
        /// The fingerprints (SHA-256) of the photo's originals as this
        /// phone computed them from the files: the photo, and the video of
        /// a Live Photo. Empty when the phone did not read them.
        public var fingerprints: [String]
        /// True when the server said it has the photo going by name, size,
        /// and time: backed up, but not proven byte for byte from here.
        public var matched: Bool
        /// True when the photo has edits on the phone. Only originals are
        /// backed up, so deleting it would lose the edit.
        public var edited: Bool

        public init(fingerprints: [String] = [], matched: Bool = false, edited: Bool = false) {
            self.fingerprints = fingerprints
            self.matched = matched
            self.edited = edited
        }

        /// Whether the phone itself checked every byte that went to the server.
        public var verified: Bool { !fingerprints.isEmpty && !matched }
    }

    public private(set) var entries: [String: Entry]

    public init(entries: [String: Entry] = [:]) {
        self.entries = entries
    }

    /// A ledger for the identifiers an older version of the app remembered
    /// as uploaded, without their fingerprints.
    public init(uploaded: Set<String>) {
        entries = Dictionary(uniqueKeysWithValues: uploaded.map { ($0, Entry(matched: true)) })
    }

    public var count: Int { entries.count }

    public func isBackedUp(_ id: String) -> Bool { entries[id] != nil }

    public subscript(id: String) -> Entry? { entries[id] }

    public mutating func record(_ id: String, _ entry: Entry) { entries[id] = entry }

    public mutating func removeAll() { entries = [:] }

    /// Every fingerprint the ledger has, to ask the server about.
    public var allFingerprints: [String] { entries.values.flatMap(\.fingerprints) }

    /// Forgets the photos of which the server no longer holds an original
    /// (it was deleted there), so that they are backed up again. Photos
    /// without fingerprints are kept. Returns how many were forgotten.
    @discardableResult
    public mutating func forget(notHeld held: Set<String>) -> Int {
        let gone = entries.filter { !$0.value.fingerprints.isEmpty && !$0.value.fingerprints.allSatisfy(held.contains) }
        for id in gone.keys { entries[id] = nil }
        return gone.count
    }

    /// Every fingerprint of the photos that could be deleted if the server
    /// holds them: verified and not edited.
    public func fingerprintsToCheck(among ids: some Sequence<String>) -> [String] {
        var out: [String] = []
        for id in ids {
            if let e = entries[id], e.verified, !e.edited { out += e.fingerprints }
        }
        return out
    }

    /// The photos among ids that are safe to delete from the phone: this
    /// phone computed the fingerprint of each original, the server holds
    /// every one of them, and there is no edit that would be lost.
    public func safeToDelete(among ids: some Sequence<String>, held: Set<String>) -> [String] {
        ids.filter { id in
            guard let e = entries[id], e.verified, !e.edited else { return false }
            return e.fingerprints.allSatisfy(held.contains)
        }
    }
}
