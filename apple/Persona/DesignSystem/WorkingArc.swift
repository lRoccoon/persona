#if os(iOS) || os(visionOS)
import BeautifulUI
import SwiftUI

/// ◐: a to-do being worked on (the To-dos list's mark, #10465; DESIGN_SYSTEM 2.5, 2.7 and 3.8): Working's amber arc,
/// backed by the unified `SpinningArc` primitive (compositor-driven, paused off screen / on hidden tabs / inactive
/// scenes via `VisibleWork`, held still with Reduce Motion, and capped to the breathing frame-rate budget).
/// Not `WorkingIndicator`: the system's mini spinner neither pauses off screen nor holds still with Reduce Motion,
/// and it is drawn at its own size rather than a text mark's (`markXS`, scaled).
struct WorkingArc: View {
    var size: CGFloat = Theme.Size.markXS

    var body: some View {
        SpinningArc(
            track: nil,
            head: StatusPalette.working.dot,
            lineWidth: Theme.Size.workingArcLine,
            period: Theme.Motion.workingArcTurn,
            from: 0,
            to: Theme.Size.workingArcSweep,
            roundCap: true,
            minimumFPS: Theme.Motion.breathMinimumFPS,
            preferredFPS: Theme.Motion.breathPreferredFPS
        )
        .scaledFrame(width: size, height: size)
        .allowsHitTesting(false)
        .accessibilityHidden(true) // the row's label says the state in words
    }
}
#endif
