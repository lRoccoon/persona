import SwiftUI
import Testing
@testable import BeautifulUI

@Suite struct LoadingStateTests {
    @Test func formatsUnderAMinute() {
        #expect(LoadingState.formatElapsed(0) == "0.0s")
        #expect(LoadingState.formatElapsed(3.66) == "3.6s")
        #expect(LoadingState.formatElapsed(59.99) == "59.9s")
    }

    @Test func formatsMinutes() {
        #expect(LoadingState.formatElapsed(60) == "1m 0.0s")
        #expect(LoadingState.formatElapsed(125.04) == "2m 5.0s")
    }

    @Test func driveIsAChevronWavefront() {
        // Middle row leads, outer rows trail by one step; columns step 90 ms to the right.
        let d = PixelLoader.Pattern.drive.delays.map { $0! }
        #expect(d == [0.09, 0.18, 0.27, 0, 0.09, 0.18, 0.09, 0.18, 0.27])
    }

    @Test func orbitSkipsTheCentre() {
        let d = PixelLoader.Pattern.orbit.delays
        #expect(d[4] == nil)
        #expect(d.compactMap { $0 }.count == 8)
        #expect(PixelLoader.opacity(.orbit, cell: 4, elapsed: 1) == 0.07)
    }

    @Test func reducedMotionShowsDimGrid() {
        // Elapsed -1 is what the view passes when Reduce Motion is on.
        for cell in 0..<9 {
            #expect(PixelLoader.opacity(.drive, cell: cell, elapsed: -1) == 0.15)
        }
    }

    @Test func spinningArcMotionGatingRequiresVisibilityAndMotion() {
        #expect(SpinningArc.shouldAnimate(eligible: true, reduceMotion: false, paused: false))
        #expect(!SpinningArc.shouldAnimate(eligible: false, reduceMotion: false, paused: false))
        #expect(!SpinningArc.shouldAnimate(eligible: true, reduceMotion: true, paused: false))
        #expect(!SpinningArc.shouldAnimate(eligible: true, reduceMotion: false, paused: true))
    }

    @Test func spinningArcClampsFrameRateBounds() {
        let defaults = SpinningArc.clampedFrameRate(minimum: SpinningArc.defaultMinimumFPS,
                                                    preferred: SpinningArc.defaultPreferredFPS)
        #expect(defaults.minimum == 10 && defaults.maximum == 30 && defaults.preferred == 30)

        let inverted = SpinningArc.clampedFrameRate(minimum: 60, preferred: 24)
        #expect(inverted.minimum == 24 && inverted.maximum == 24 && inverted.preferred == 24)

        let nonFinite = SpinningArc.clampedFrameRate(minimum: .nan, preferred: .infinity)
        #expect(nonFinite.minimum == 10 && nonFinite.maximum == 30 && nonFinite.preferred == 30)

        let floored = SpinningArc.clampedFrameRate(minimum: 0, preferred: -5)
        #expect(floored.minimum == 1 && floored.maximum == 1 && floored.preferred == 1)
    }

    @Test func visibleWorkStateTracksMountScrollTabAndScene() {
        var state = BUIVisibleWorkState()
        #expect(!state.eligible(tabActive: true, sceneActive: true))
        state.mounted = true
        #expect(state.eligible(tabActive: true, sceneActive: true))
        #expect(!state.eligible(tabActive: false, sceneActive: true))
        #expect(!state.eligible(tabActive: true, sceneActive: false))
        state.onScreen = false
        #expect(!state.eligible(tabActive: true, sceneActive: true))
        state.unmount()
        #expect(!state.mounted && state.onScreen)
        #expect(!state.eligible(tabActive: true, sceneActive: true))
    }
}
