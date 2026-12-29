import Foundation
import PersonaWire
import Testing
import UIKit
@testable import Persona

@MainActor
struct AsyncDecodeAndAttachTests {
    private func solidPNG(size: CGSize = CGSize(width: 64, height: 64), color: UIColor = .systemBlue) throws -> (UIImage, Data) {
        let format = UIGraphicsImageRendererFormat()
        format.scale = 1
        let image = UIGraphicsImageRenderer(size: size, format: format).image { ctx in
            color.setFill()
            ctx.fill(CGRect(origin: .zero, size: size))
        }
        let data = try #require(image.pngData())
        return (image, data)
    }

    @Test func personaStoreLoadsAvatarAndFramesAsyncAndPopulatesMemoryCache() async throws {
        let root = FileManager.default.temporaryDirectory
            .appendingPathComponent("persona-async-decode-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: root) }
        let suite = "com.persona.tests.async-decode.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }

        let manifest = try PersonaTests.decode()
        let rev = "r1"
        let packDir = root.appending(path: "\(manifest.id)/\(rev)", directoryHint: .isDirectory)
        let (_, pngData) = try solidPNG(size: CGSize(width: 64, height: 64))
        for rel in manifest.files {
            let fileURL = packDir.appending(path: rel)
            try FileManager.default.createDirectory(at: fileURL.deletingLastPathComponent(), withIntermediateDirectories: true)
            try pngData.write(to: fileURL)
        }

        let persona = Persona(id: manifest.id, name: manifest.name, subtitle: manifest.subtitle, rev: rev, manifest: manifest)
        let store = PersonaStore(root: root, defaults: defaults)

        // Memory-only cache reads must return nil before async decode runs (no sync disk I/O in body).
        #expect(store.cachedAvatar(persona, points: 32, scale: 2) == nil)
        #expect(store.cachedFrames(persona, .idle) == nil)

        // Async loaders decode off the main actor and populate the memory caches for subsequent O(1) hits.
        let face = try #require(await store.loadAvatar(persona, points: 32, scale: 2))
        #expect(store.cachedAvatar(persona, points: 32, scale: 2) === face)

        let frames = try #require(await store.loadFrames(persona, .idle))
        #expect(frames.images.count == 1)
        #expect(store.cachedFrames(persona, .idle) === frames)
    }

    @Test func messagePhotosAsyncHelpersEncodeAndDecodeOffMainActor() async throws {
        let (image, pngData) = try solidPNG(size: CGSize(width: 120, height: 80), color: .systemGreen)

        let encoded = try #require(await MessagePhotos.encodeAsync(image, maxSide: 40))
        #expect(encoded.1.mime == "image/jpeg")
        #expect(!encoded.1.data.isEmpty)
        #expect(max(encoded.0.size.width, encoded.0.size.height) <= 40.5)

        let decoded = try #require(await MessagePhotos.decodeAndEncodeAsync(pngData, maxSide: 32))
        #expect(decoded.encoded.1.mime == "image/jpeg")
        #expect(!decoded.encoded.1.data.isEmpty)
        #expect(max(decoded.encoded.0.size.width, decoded.encoded.0.size.height) <= 32.5)
    }

    @Test func composerAttachmentsAddAsyncRecordsEditAndRespectsLimits() async throws {
        let (image, _) = try solidPNG(size: CGSize(width: 64, height: 64), color: .systemOrange)
        let attachments = ComposerAttachments()
        let model = AppModel()
        let limits = ImageLimits(requestBytes: 4 << 20, imageBytes: 500_000, maxSide: 64, perMessage: 1)

        let firstEdit = EditedImage(source: image)
        await attachments.addAsync(firstEdit, model: model, limits: limits, spill: nil)
        #expect(attachments.images.count == 1)
        let added = try #require(attachments.images.first?.0)
        #expect(attachments.edits(of: added) != nil)

        // A second image exceeding perMessage spills rather than growing `images`.
        var spilled = 0
        let secondEdit = EditedImage(source: image)
        await attachments.addAsync(secondEdit, model: model, limits: limits, spill: { _ in spilled += 1; return true })
        #expect(attachments.images.count == 1)
        #expect(spilled == 1)
    }

    @Test func attachLibraryAssetsBatchReturnsEmptyOffMainActorForEmptyIDs() async {
        let map = await AttachLibrary.assets(for: [])
        #expect(map.isEmpty)
    }

    @Test func productionViewsAndAttachmentPathsAvoidSyncDecodeAndPerItemPhotosFetch() throws {
        let appleRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()

        func text(_ relativePath: String) throws -> String {
            try String(contentsOf: appleRoot.appending(path: relativePath), encoding: .utf8)
        }

        let personaViews = try text("Persona/Persona/PersonaViews.swift")
        #expect(!personaViews.contains("personas.avatar("))
        #expect(!personaViews.contains("personas.frames("))

        let settingsView = try text("Persona/Views/Settings/SettingsView.swift")
        #expect(!settingsView.contains("personas.avatar("))

        for path in [
            "Persona/Views/Assistant/AssistantView.swift",
            "Persona/Views/Chat/ChatView.swift",
            "Persona/Views/Chat/ChatComposerHost.swift",
            "Persona/Views/Chat/AttachSheet.swift",
            "Persona/Views/Chat/ComposerParts.swift",
            "Persona/Views/Chat/Forward.swift",
            "Persona/Views/NewChat/NewAgentAttachments.swift",
        ] {
            let source = try text(path)
            #expect(!source.contains("MessagePhotos.add("), "\(path) must use async off-main-actor encoding")
        }

        let attachSheet = try text("Persona/Views/Chat/AttachSheet.swift")
        #expect(!attachSheet.contains("AttachLibrary.asset("))
        #expect(!attachSheet.contains("func asset(_ id: String)"))
    }
}
