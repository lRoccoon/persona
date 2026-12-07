import Foundation
import LoomCore
import LoomCompiler

/// The Persona host profile: the prelude, the `hub` and `app` library declarations and the strings, all read from
/// this package's `Profile` folder — the same folder `loomc --profile` checks, tests and renders, so a screen that
/// passes `loomc test` compiles the same way in the app.
public final class PersonaProfile {
    public struct Failure: Error, CustomStringConvertible {
        public let description: String
    }

    public let root: URL
    public let screensRoot: URL
    public let prelude: String
    public let preludeDocs: String
    public let declarations: [LoomLibrary]
    public let strings: [String: [String: String]]
    /// Sorted screen names from the profile load, excluding `.test.loom` files.
    public let screens: [String]
    private let screenSources: [String: Result<String, Error>]

    public static let languages = ["en", "zh-Hans", "ja"]

    private init(root: URL, screensRoot: URL, prelude: String, preludeDocs: String, declarations: [LoomLibrary],
                 strings: [String: [String: String]], screens: [String], screenSources: [String: Result<String, Error>]) {
        self.root = root
        self.screensRoot = screensRoot
        self.prelude = prelude
        self.preludeDocs = preludeDocs
        self.declarations = declarations
        self.strings = strings
        self.screens = screens
        self.screenSources = screenSources
    }

    /// Read and decode the profile and its screen sources before handing the new instance to the caller.
    public nonisolated static func load(root: URL, screensRoot: URL) async throws -> sending PersonaProfile {
        let config = try JSONDecoder().decode(ProfileFile.self, from: Data(contentsOf: root.appendingPathComponent("profile.json")))
        let prelude = try String(contentsOf: root.appendingPathComponent(config.prelude), encoding: .utf8)
        let preludeDocs = (try? String(contentsOf: root.appendingPathComponent(config.preludeDocs ?? "prelude.md"), encoding: .utf8)) ?? ""
        var declarations: [LoomLibrary] = []
        for path in config.libraries {
            let file = root.appendingPathComponent(path)
            declarations.append(try LibraryFile.decode(Data(contentsOf: file), file: file))
        }
        var strings: [String: [String: String]] = [:]
        for language in Self.languages {
            let file = root.appendingPathComponent("strings/\(language).json")
            strings[language] = try JSONDecoder().decode([String: String].self, from: Data(contentsOf: file))
        }
        let files = (try? FileManager.default.contentsOfDirectory(atPath: screensRoot.path)) ?? []
        let names = files.filter { $0.hasSuffix(".loom") && !$0.hasSuffix(".test.loom") }
            .map { String($0.dropLast(5)) }.sorted()
        // An unreadable screen still belongs to the catalog and reports its error when opened.
        var sources: [String: Result<String, Error>] = [:]
        for name in names {
            let file = screensRoot.appendingPathComponent("\(name).loom")
            do {
                sources[name] = .success(try String(contentsOf: file, encoding: .utf8))
            } catch {
                sources[name] = .failure(error)
            }
        }
        return PersonaProfile(root: root, screensRoot: screensRoot, prelude: prelude, preludeDocs: preludeDocs,
                              declarations: declarations, strings: strings, screens: names, screenSources: sources)
    }

    /// The profile bundled with this package.
    public nonisolated static func bundled() async throws -> sending PersonaProfile {
        guard let bundle = resourceBundle(),
              let root = bundle.url(forResource: "Profile", withExtension: nil),
              let screens = bundle.url(forResource: "Screens", withExtension: nil) else {
            throw Failure(description: "the Profile or Screens folder is missing from the bundle")
        }
        return try await load(root: root, screensRoot: screens)
    }

    /// SwiftPM's resource bundle for this target, found the way its generated `Bundle.module` finds it (next to the
    /// app's resources, next to this module, or beside the executable), without depending on that generated accessor.
    static func resourceBundle() -> Bundle? {
        let name = "PersonaMac_PersonaMacLoom.bundle"
        let places = [Bundle.main.resourceURL, Bundle(for: PersonaProfile.self).resourceURL, Bundle.main.bundleURL,
                      Bundle(for: PersonaProfile.self).bundleURL.deletingLastPathComponent()]
        for place in places.compactMap({ $0 }) {
            if let bundle = Bundle(url: place.appendingPathComponent(name)) { return bundle }
        }
        return nil
    }

    /// Declarations only (for compiling and for `LoomHostProfile`); the app adds the implementations.
    public func libraries() -> LoomLibraries {
        LoomLibraries.standard.merged(with: LoomLibraries(declarations))
    }

    public var hostProfile: LoomHostProfile {
        let prelude = self.prelude
        let docs = self.preludeDocs
        return LoomHostProfile(name: "Persona", prelude: { prelude }, preludeDocs: { docs }, libraries: { [weak self] in
            self?.libraries() ?? LoomLibraries.standard
        })
    }

    public func source(of screen: String) throws -> String {
        guard let source = screenSources[screen] else { throw Failure(description: "no screen \(screen)") }
        return try source.get()
    }

    /// Loom's recursive code generation can exhaust the stack of a Swift concurrency worker thread.
    @MainActor
    public func compile(_ screen: String, libraries: LoomLibraries? = nil) throws -> Document {
        try LoomCompiler.compile(try source(of: screen), prelude: prelude, libraries: libraries ?? self.libraries(),
                                 trust: .app, sourceID: "\(screen).loom")
    }

    /// The strings for a language, falling back key by key to English.
    public func strings(for preferred: [String]) -> [String: String] {
        let english = strings["en"] ?? [:]
        for language in preferred {
            let match = Self.languages.first { language == $0 || language.hasPrefix($0 + "-") || (language.hasPrefix("zh") && $0 == "zh-Hans") }
            if let match, let table = strings[match] { return english.merging(table) { _, new in new } }
        }
        return english
    }

    /// Keys every screen may use: `Error.<code>` is looked up from a code at run time.
    public func errorCode(_ code: String) -> String {
        let key = "Error.\(code)"
        return strings["en"]?[key] != nil ? code : "http"
    }
}

private struct ProfileFile: Decodable {
    let name: String
    let prelude: String
    let preludeDocs: String?
    let libraries: [String]
}

/// The library manifest format `loomc --library` reads.
enum LibraryFile {
    struct Manifest: Decodable {
        let name: String
        let summary: String
        let functions: [Function]
    }

    struct Function: Decodable {
        let name: String
        let parameters: [String]
        let optional: Int?
        let kind: String
        let access: String
        let summary: String
        let returnType: String?
        let examples: [String]?
    }

    static func decode(_ data: Data, file: URL) throws -> LoomLibrary {
        let manifest = try JSONDecoder().decode(Manifest.self, from: data)
        let functions = try manifest.functions.map { f -> LoomFunction in
            let kinds: [String: LoomFunction.Kind] = ["pure": .pure, "action": .action, "async": .async, "source": .source]
            let accesses: [String: LoomAccess] = ["public": .public, "user": .user, "app": .app]
            guard let kind = kinds[f.kind], let access = accesses[f.access], f.name.hasPrefix(manifest.name + ".") else {
                throw PersonaProfile.Failure(description: "invalid declaration \(f.name) in \(file.lastPathComponent)")
            }
            return LoomFunction(f.name, f.parameters, optional: f.optional ?? 0, kind: kind, access: access,
                                returnType: f.returnType, example: f.examples?.first, summary: f.summary)
        }
        return LoomLibrary(name: manifest.name, summary: manifest.summary, functions: functions)
    }
}
