import CoreGraphics
import Testing
@testable import Persona

/// A long code block's title bar stays at the top of the chat while the block scrolls under it, and leaves with the
/// block's bottom edge (`CodeBarPin`, #25186). In the bar's own coordinates: its top is 0, here a 32 pt bar on a
/// block 1,000 pt tall.
struct CodeBarPinTests {
    private let bar: CGFloat = 32
    private let bottom: CGFloat = 1_000

    @Test func aBlockBelowTheLineLeavesItsBarWhereItIs() {
        // the block's top is on screen, 200 pt under the header
        #expect(CodeBarPin.offset(bar: bar, blockBottom: bottom, line: -200) == 0)
        #expect(CodeBarPin.offset(bar: bar, blockBottom: bottom, line: 0) == 0)
    }

    @Test func aBlockScrolledUnderTheLineHasItsBarThere() {
        // 400 pt of the block are above the line: the bar is drawn 400 pt down, at the line
        #expect(CodeBarPin.offset(bar: bar, blockBottom: bottom, line: 400) == 400)
        #expect(CodeBarPin.offset(bar: bar, blockBottom: bottom, line: 967.5) == 967.5)
    }

    @Test func theBarLeavesWithTheBlocksBottomEdge() {
        // the bar never goes past the block: at most its height above the block's bottom
        #expect(CodeBarPin.offset(bar: bar, blockBottom: bottom, line: 968) == 968)
        #expect(CodeBarPin.offset(bar: bar, blockBottom: bottom, line: 990) == 968)
        #expect(CodeBarPin.offset(bar: bar, blockBottom: bottom, line: 5_000) == 968)
    }

    @Test func aBlockNoTallerThanItsBarNeverMovesIt() {
        #expect(CodeBarPin.offset(bar: bar, blockBottom: bar, line: 100) == 0)
        #expect(CodeBarPin.offset(bar: bar, blockBottom: 0, line: 100) == 0)
    }
}
