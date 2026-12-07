import Dispatch
import Synchronization
import XCTest
import PersonaMacLoom

private enum BundledProfileLoadError: Error {
    case timedOut
}

/// Load on the global executor so XCTest can keep running synchronously on the main thread.
@MainActor
func loadBundledProfile() throws -> PersonaProfile {
    let finished = DispatchSemaphore(value: 0)
    let result = Mutex<Result<PersonaProfile, Error>?>(nil)
    Task.detached {
        defer { finished.signal() }
        do {
            let profile = try await PersonaProfile.bundled()
            result.withLock { $0 = .success(profile) }
        } catch {
            result.withLock { $0 = .failure(error) }
        }
    }

    guard finished.wait(timeout: .now() + 10) == .success else {
        throw BundledProfileLoadError.timedOut
    }
    let loaded = result.withLock { stored in
        defer { stored = nil }
        return stored
    }
    return try XCTUnwrap(loaded).get()
}
