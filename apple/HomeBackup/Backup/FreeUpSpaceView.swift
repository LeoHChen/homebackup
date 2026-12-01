import Photos
import SwiftUI

/// Lists the photos that are safely on the home server and offers to
/// delete them from this iPhone.
struct FreeUpSpaceView: View {
    enum Age: Int, CaseIterable, Identifiable {
        case month = 30, halfYear = 182, year = 365, any = 0
        var id: Int { rawValue }
        var title: String {
            switch self {
            case .month: "Older than a month"
            case .halfYear: "Older than 6 months"
            case .year: "Older than a year"
            case .any: "Any age"
            }
        }
        var cutoff: Date { rawValue == 0 ? .distantFuture : Date(timeIntervalSinceNow: -Double(rawValue) * 86400) }
    }

    @State private var backup = BackupManager.shared
    @State private var age = Age.month
    @State private var keepFavorites = true
    @State private var review: BackupManager.Review?
    @State private var checking = false
    @State private var error: String?
    @State private var confirming = false
    @State private var deleted: Int?

    var body: some View {
        Form {
            Section {
                Picker("Photos to remove", selection: $age) {
                    ForEach(Age.allCases) { Text($0.title).tag($0) }
                }
                Toggle("Keep favorites on this iPhone", isOn: $keepFavorites)
            } footer: {
                Text("Only photos whose originals this iPhone has compared, byte for byte, with what the server holds are offered. The server is asked again right before anything is deleted.")
            }

            Section {
                if checking {
                    HStack { ProgressView(); Text("Asking the server…").foregroundStyle(.secondary) }
                } else if let review {
                    if review.safe.isEmpty {
                        Text("Nothing to remove with these settings.").foregroundStyle(.secondary)
                    } else {
                        LabeledContent("Safe to remove", value: "\(review.safe.count) photos and videos")
                        LabeledContent("Space on this iPhone", value: ByteCountFormatter.string(fromByteCount: review.bytes, countStyle: .file))
                        ThumbnailStrip(assets: review.safe.prefix(40).map(\.asset))
                    }
                    kept(review)
                }
                if let error { Text(error).foregroundStyle(.red).font(.footnote) }
                if let deleted { Text("Removed \(deleted). They stay in Recently Deleted for 30 days.").font(.footnote) }
            }

            if let review, !review.safe.isEmpty {
                Section {
                    Button("Remove \(review.safe.count) from this iPhone…", role: .destructive) { confirming = true }
                } footer: {
                    Text("If iCloud Photos is on, removing a photo here removes it from iCloud and from your other Apple devices too. The originals stay on your home server. Edits, albums, and favorites are not part of the backup.")
                }
            }
        }
        .navigationTitle("Free up space")
        .navigationBarTitleDisplayMode(.inline)
        .task(id: "\(age.rawValue)-\(keepFavorites)") { await check() }
        .confirmationDialog("Remove from this iPhone?", isPresented: $confirming, titleVisibility: .visible) {
            Button("Check the server and remove", role: .destructive) { Task { await remove() } }
        } message: {
            Text("The server is asked once more which of these it holds. iOS then asks you to confirm, and the photos go to Recently Deleted for 30 days.")
        }
    }

    @ViewBuilder private func kept(_ r: BackupManager.Review) -> some View {
        let notes: [(Int, String)] = [
            (r.recent, "newer than chosen"),
            (r.favorites, "favorites"),
            (r.edited, "edited on this iPhone (the edit is not backed up)"),
            (r.unverified, "on the server, but not compared byte for byte from this iPhone"),
            (r.missingOnServer, "not found on the server just now"),
        ].filter { $0.0 > 0 }
        if !notes.isEmpty {
            VStack(alignment: .leading, spacing: 4) {
                Text("Staying on this iPhone").font(.footnote.weight(.semibold))
                ForEach(notes, id: \.1) { n in
                    Text("\(n.0) \(n.1)").font(.footnote).foregroundStyle(.secondary)
                }
            }
        }
    }

    private func check() async {
        checking = true
        error = nil
        defer { checking = false }
        do {
            review = try await backup.removable(before: age.cutoff, keepFavorites: keepFavorites)
        } catch {
            review = nil
            self.error = "Could not ask the server: \(error.localizedDescription)"
        }
    }

    private func remove() async {
        error = nil
        deleted = nil
        do {
            // Ask again: only what the server holds at this moment goes.
            let fresh = try await backup.removable(before: age.cutoff, keepFavorites: keepFavorites)
            review = fresh
            guard !fresh.safe.isEmpty else { return }
            try await backup.delete(fresh.safe)
            deleted = fresh.safe.count
            await check()
        } catch {
            // Also when the person says no to iOS's own question.
            self.error = "Nothing was removed: \(error.localizedDescription)"
        }
    }
}

/// A row of small thumbnails from the photo library.
private struct ThumbnailStrip: View {
    let assets: [PHAsset]

    var body: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            LazyHStack(spacing: 4) {
                ForEach(assets, id: \.localIdentifier) { AssetThumbnail(asset: $0) }
            }
        }
        .frame(height: 64)
    }
}

private struct AssetThumbnail: View {
    let asset: PHAsset
    @State private var image: UIImage?

    var body: some View {
        Group {
            if let image {
                Image(uiImage: image).resizable().scaledToFill()
            } else {
                Color.secondary.opacity(0.2)
            }
        }
        .frame(width: 64, height: 64)
        .clipShape(RoundedRectangle(cornerRadius: 6))
        .task {
            let opts = PHImageRequestOptions()
            opts.deliveryMode = .opportunistic
            opts.isNetworkAccessAllowed = false
            PHImageManager.default().requestImage(for: asset, targetSize: CGSize(width: 160, height: 160),
                                                  contentMode: .aspectFill, options: opts) { img, _ in
                if let img { image = img }
            }
        }
    }
}
