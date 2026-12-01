import BackgroundTasks
import Foundation
import HomeBackupKit
import Observation
import Photos

/// Backs up the photo library (including iCloud Photos originals) to the
/// home server. Each photo is sent once, and not at all when the server
/// has its content already, from whatever device it came.
///
/// A run has two parts. First the phone asks the server which originals it
/// has, by name, size, and capture time: that costs nothing and settles a
/// library that was copied to the server from a computer before. Then the
/// rest are fetched (from iCloud if need be), fingerprinted, and uploaded.
/// The fingerprints are kept in a ledger, which is what "Free up space"
/// goes by.
@MainActor @Observable
final class BackupManager: NSObject, PHPhotoLibraryChangeObserver {
    static let shared = BackupManager()
    static let taskID = "com.github.leohchen.homebackup.backup"

    var enabled: Bool {
        didSet { UserDefaults.standard.set(enabled, forKey: "backupEnabled") }
    }
    private(set) var running = false
    private(set) var total = 0
    private(set) var done = 0
    private(set) var current: String?
    private(set) var lastError: String?
    private(set) var lastRun: Date?
    private(set) var authorization = PHPhotoLibrary.authorizationStatus(for: .readWrite)

    private(set) var ledger: BackupLedger
    private static let support = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
    private let ledgerFile = BackupManager.support.appendingPathComponent("backup-ledger.json")
    private let oldUploadedFile = BackupManager.support.appendingPathComponent("uploaded-assets.json")
    private var task: Task<Void, Never>?
    private var observing = false
    private var changeTimer: Task<Void, Never>?

    override init() {
        enabled = UserDefaults.standard.bool(forKey: "backupEnabled")
        if let data = try? Data(contentsOf: ledgerFile), let l = try? JSONDecoder().decode(BackupLedger.self, from: data) {
            ledger = l
        } else if let data = try? Data(contentsOf: oldUploadedFile), let s = try? JSONDecoder().decode(Set<String>.self, from: data) {
            ledger = BackupLedger(uploaded: s) // from a version that kept no fingerprints
        } else {
            ledger = BackupLedger()
        }
        super.init()
    }

    var remaining: Int { max(0, total - done) }

    func requestAccess() async {
        authorization = await PHPhotoLibrary.requestAuthorization(for: .readWrite)
    }

    // MARK: When it runs

    static func registerBackgroundTask() {
        BGTaskScheduler.shared.register(forTaskWithIdentifier: taskID, using: nil) { task in
            guard let task = task as? BGProcessingTask else { return }
            Task { @MainActor in
                let manager = BackupManager.shared
                task.expirationHandler = { Task { @MainActor in manager.stop() } }
                await manager.runNow()
                task.setTaskCompleted(success: manager.lastError == nil)
                manager.scheduleBackground()
            }
        }
    }

    func scheduleBackground() {
        guard enabled else { return }
        let req = BGProcessingTaskRequest(identifier: Self.taskID)
        req.requiresNetworkConnectivity = true
        req.requiresExternalPower = false
        req.earliestBeginDate = Date(timeIntervalSinceNow: 30 * 60)
        try? BGTaskScheduler.shared.submit(req)
    }

    func start() {
        guard enabled, task == nil else { return }
        observeLibrary()
        task = Task { await runNow() }
    }

    func stop() {
        task?.cancel()
        task = nil
    }

    /// A new photo starts a run a few seconds later, while the app is open
    /// or still awake in the background.
    private func observeLibrary() {
        guard !observing, authorization == .authorized || authorization == .limited else { return }
        observing = true
        PHPhotoLibrary.shared().register(self)
    }

    nonisolated func photoLibraryDidChange(_ changeInstance: PHChange) {
        Task { @MainActor in
            self.changeTimer?.cancel()
            self.changeTimer = Task {
                try? await Task.sleep(for: .seconds(5))
                if !Task.isCancelled { self.start() }
            }
        }
    }

    // MARK: A run

    func runNow() async {
        guard !running, let client = AppModel.shared.client else { return }
        if authorization != .authorized && authorization != .limited { await requestAccess() }
        guard authorization == .authorized || authorization == .limited else {
            lastError = "Allow access to Photos in Settings to back up."
            return
        }
        observeLibrary()
        running = true
        lastError = nil
        defer {
            running = false
            current = nil
            lastRun = Date()
            task = nil
            saveLedger()
        }

        await recheck(client: client)

        let opts = PHFetchOptions()
        opts.sortDescriptors = [NSSortDescriptor(key: "creationDate", ascending: false)]
        let result = PHAsset.fetchAssets(with: opts)
        var pending: [PHAsset] = []
        result.enumerateObjects { asset, _, _ in
            if !self.ledger.isBackedUp(asset.localIdentifier) { pending.append(asset) }
        }
        total = result.count
        done = total - pending.count
        let before = done

        pending = await settleKnown(pending, client: client)

        let source = AppModel.shared.backupSource
        for asset in pending {
            if Task.isCancelled { break }
            do {
                let fingerprints = try await upload(asset, to: source, client: client)
                ledger.record(asset.localIdentifier, .init(fingerprints: fingerprints, edited: Self.isEdited(asset)))
                done += 1
                if done % 20 == 0 { saveLedger() }
            } catch is CancellationError {
                break
            } catch {
                lastError = error.localizedDescription
                if (error as? URLError)?.code == .notConnectedToInternet || (error as? URLError)?.code == .cannotConnectToHost {
                    break // server unreachable: try again later
                }
            }
        }
        if done > before { await PhotoIndex.shared.refresh() }
    }

    /// Once a day, asks the server whether it still holds everything the
    /// ledger says is backed up. What was deleted there since is backed up
    /// again in this run.
    private func recheck(client: HomeBackupClient) async {
        let last = UserDefaults.standard.object(forKey: "backupRechecked") as? Date ?? .distantPast
        guard Date().timeIntervalSince(last) > 86400, ledger.count > 0 else { return }
        guard let held = try? await client.held(ledger.allFingerprints) else { return } // an older server, or unreachable
        if ledger.forget(notHeld: held) > 0 { saveLedger() }
        UserDefaults.standard.set(Date(), forKey: "backupRechecked")
    }

    /// The originals of a photo that are backed up: the photo or video as
    /// taken (not edits), and the video of a Live Photo.
    private static func originals(of asset: PHAsset) -> [PHAssetResource] {
        let resources = PHAssetResource.assetResources(for: asset)
        let primary: [PHAssetResourceType] = asset.mediaType == .video ? [.video] : [.photo]
        var picks = resources.filter { primary.contains($0.type) }
        if picks.isEmpty, let first = resources.first { picks = [first] }
        picks += resources.filter { $0.type == .pairedVideo }
        return picks
    }

    private static func isEdited(_ asset: PHAsset) -> Bool {
        PHAssetResource.assetResources(for: asset).contains { $0.type == .adjustmentData }
    }

    /// The size of an original, which PhotoKit knows without fetching it.
    /// There is no public property for it; without it the photo is simply
    /// fingerprinted like any other.
    static func size(of resource: PHAssetResource) -> Int64? {
        guard resource.responds(to: NSSelectorFromString("fileSize")),
              let n = resource.value(forKey: "fileSize") as? NSNumber, n.int64Value > 0 else { return nil }
        return n.int64Value
    }

    /// Asks the server which of the photos it has already and records
    /// those; returns the rest.
    private func settleKnown(_ assets: [PHAsset], client: HomeBackupClient) async -> [PHAsset] {
        var rest: [PHAsset] = []
        for start in stride(from: 0, to: assets.count, by: 400) {
            if Task.isCancelled { return rest + assets[start...] }
            let batch = Array(assets[start..<min(start + 400, assets.count)])
            var asked: [OriginalInfo] = []
            var spans: [(asset: PHAsset, range: Range<Int>)?] = []
            for asset in batch {
                let infos = Self.originals(of: asset).compactMap { res -> OriginalInfo? in
                    guard let size = Self.size(of: res), let taken = asset.creationDate else { return nil }
                    return OriginalInfo(name: res.originalFilename, size: size, taken: taken)
                }
                if infos.isEmpty || infos.count != Self.originals(of: asset).count {
                    spans.append(nil)
                } else {
                    spans.append((asset, asked.count..<asked.count + infos.count))
                    asked += infos
                }
            }
            let known: [KnownOriginal?]
            do {
                known = asked.isEmpty ? [] : try await client.known(asked)
            } catch {
                // An older server, or it cannot be reached: fingerprint them all.
                return rest + assets[start...]
            }
            for (asset, span) in zip(batch, spans) {
                guard let span, span.range.allSatisfy({ known[$0] != nil }) else {
                    rest.append(asset)
                    continue
                }
                ledger.record(asset.localIdentifier, .init(fingerprints: span.range.compactMap { known[$0]?.sha256 },
                                                           matched: true, edited: Self.isEdited(asset)))
                done += 1
            }
            saveLedger()
        }
        return rest
    }

    /// Uploads the originals of a photo and returns their fingerprints.
    private func upload(_ asset: PHAsset, to source: String, client: HomeBackupClient) async throws -> [String] {
        let date = asset.creationDate ?? Date()
        let comps = Calendar(identifier: .gregorian).dateComponents(in: .current, from: date)
        let folder = String(format: "%04d/%02d", comps.year ?? 1970, comps.month ?? 1)

        var fingerprints: [String] = []
        for res in Self.originals(of: asset) {
            current = res.originalFilename
            let tmp = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
            defer { try? FileManager.default.removeItem(at: tmp) }
            let opts = PHAssetResourceRequestOptions()
            opts.isNetworkAccessAllowed = true // iCloud Photos: download the original
            try await PHAssetResourceManager.default().writeData(for: res, toFile: tmp, options: opts)
            let (_, fingerprint) = try HomeBackupClient.sizeAndSHA256(of: tmp)
            let assetID = res.type == .pairedVideo ? asset.localIdentifier + "/video" : asset.localIdentifier
            _ = try await client.upload(UploadRequest(fileURL: tmp, source: source,
                                                      path: folder + "/" + res.originalFilename,
                                                      assetId: assetID, created: date))
            fingerprints.append(fingerprint)
        }
        return fingerprints
    }

    private func saveLedger() {
        try? FileManager.default.createDirectory(at: ledgerFile.deletingLastPathComponent(), withIntermediateDirectories: true)
        if let data = try? JSONEncoder().encode(ledger) { try? data.write(to: ledgerFile, options: .atomic) }
    }

    /// Forgets what was backed up (the server still stores nothing twice).
    func resetLedger() {
        ledger.removeAll()
        saveLedger()
        try? FileManager.default.removeItem(at: oldUploadedFile)
    }

    // MARK: Free up space

    /// A photo that can be deleted from this phone.
    struct Removable: Identifiable {
        var asset: PHAsset
        var bytes: Int64
        var id: String { asset.localIdentifier }
    }

    /// What `removable` found.
    struct Review {
        /// Safe to delete: this phone fingerprinted every original, and the
        /// server holds each one right now.
        var safe: [Removable] = []
        /// Backed up, but left alone, and why.
        var edited = 0, unverified = 0, missingOnServer = 0, favorites = 0, recent = 0
        var bytes: Int64 { safe.reduce(0) { $0 + $1.bytes } }
    }

    /// Works out which photos taken before `before` can be deleted from the
    /// phone, asking the server which fingerprints it holds at this moment.
    func removable(before: Date, keepFavorites: Bool) async throws -> Review {
        guard let client = AppModel.shared.client else { throw URLError(.userAuthenticationRequired) }
        var review = Review()
        var candidates: [PHAsset] = []
        let all = PHAsset.fetchAssets(with: nil)
        all.enumerateObjects { asset, _, _ in
            guard let entry = self.ledger[asset.localIdentifier] else { return }
            if entry.edited || Self.isEdited(asset) { review.edited += 1 }
            else if !entry.verified { review.unverified += 1 }
            else if keepFavorites && asset.isFavorite { review.favorites += 1 }
            else if (asset.creationDate ?? .distantFuture) >= before { review.recent += 1 }
            else { candidates.append(asset) }
        }
        let ids = candidates.map(\.localIdentifier)
        let held = try await client.held(ledger.fingerprintsToCheck(among: ids))
        let safe = Set(ledger.safeToDelete(among: ids, held: held))
        review.missingOnServer = ids.count - safe.count
        review.safe = candidates.filter { safe.contains($0.localIdentifier) }.map { asset in
            Removable(asset: asset, bytes: Self.originals(of: asset).reduce(0) { $0 + (Self.size(of: $1) ?? 0) })
        }
        return review
    }

    /// Deletes photos from this phone after iOS has asked the person. They
    /// stay in Recently Deleted for 30 days.
    func delete(_ items: [Removable]) async throws {
        let assets = items.map(\.asset) as NSArray
        try await PHPhotoLibrary.shared().performChanges {
            PHAssetChangeRequest.deleteAssets(assets)
        }
    }
}
