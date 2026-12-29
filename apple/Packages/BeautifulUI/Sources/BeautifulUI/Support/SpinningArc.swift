import SwiftUI
#if canImport(QuartzCore)
import QuartzCore
#endif
#if canImport(UIKit)
import UIKit
#endif

public extension EnvironmentValues {
    /// Whether this view's tab/page is in front. True outside any tab container; host apps can bridge their tab scope here.
    @Entry var buiTabIsActive = true
}

/// Scene-phase policy for display-only animations: on iOS and visionOS an inactive/background scene pauses them,
/// while a visible macOS window continues animating when another app takes focus.
public enum BUIVisibleScenePolicy {
    public static func permits(_ phase: ScenePhase) -> Bool {
        #if os(iOS) || os(visionOS)
        phase == .active
        #else
        true
        #endif
    }
}

/// Display-only visibility state: mounted, on the active tab, in an active scene, and at least partly on screen.
/// Outside a scroll container no visibility callback arrives, so mounted content defaults to on-screen.
public struct BUIVisibleWorkState: Equatable, Sendable {
    public var mounted: Bool
    public var onScreen: Bool

    public init(mounted: Bool = false, onScreen: Bool = true) {
        self.mounted = mounted
        self.onScreen = onScreen
    }

    public func eligible(tabActive: Bool, sceneActive: Bool) -> Bool {
        mounted && onScreen && tabActive && sceneActive
    }

    public mutating func unmount() {
        mounted = false
        onScreen = true
    }
}

/// Gates display-only animations so hidden tabs, scrolled-off rows, and inactive scenes stop burning render-server work.
public struct BUIVisibleWork<Content: View>: View {
    @Environment(\.buiTabIsActive) private var tabActive
    @Environment(\.scenePhase) private var phase
    @State private var visibility = BUIVisibleWorkState()
    private let content: (Bool) -> Content

    public init(@ViewBuilder content: @escaping (Bool) -> Content) {
        self.content = content
    }

    public var body: some View {
        content(visibility.eligible(tabActive: tabActive, sceneActive: BUIVisibleScenePolicy.permits(phase)))
            .onAppear { visibility.mounted = true }
            .onDisappear { visibility.unmount() }
            .onScrollVisibilityChange(threshold: 0.01) { visibility.onScreen = $0 }
    }
}

/// Unified loading arc primitive turning over an optional still track (`WorkingArc`, `BUISpinner`, `ProgressRing`).
///
/// On iOS/visionOS it runs as a Core Animation layer with `BUIVisibleWork` offscreen/tab/scene pausing, Reduce Motion
/// stopping, and a bounded `CAFrameRateRange` (10–30 fps by default so small spinners avoid 120 Hz ProMotion drain).
/// The render server turns it without per-frame main-thread work while keeping the app idle for XCUITest.
public struct SpinningArc: View {
    public nonisolated static let defaultMinimumFPS: Float = 10
    public nonisolated static let defaultPreferredFPS: Float = 30

    public var track: Color?
    public var head: Color
    public var lineWidth: CGFloat
    public var period: Double
    /// The arc's part of the circle, clockwise from three o'clock (as `Shape.trim`).
    public var from: CGFloat
    public var to: CGFloat
    public var roundCap: Bool
    public var paused: Bool
    public var minimumFPS: Float
    public var preferredFPS: Float
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    public init(track: Color?, head: Color, lineWidth: CGFloat, period: Double, from: CGFloat, to: CGFloat,
                roundCap: Bool = false, paused: Bool = false,
                minimumFPS: Float = Self.defaultMinimumFPS, preferredFPS: Float = Self.defaultPreferredFPS) {
        self.track = track; self.head = head; self.lineWidth = lineWidth; self.period = period
        self.from = from; self.to = to; self.roundCap = roundCap; self.paused = paused
        self.minimumFPS = minimumFPS; self.preferredFPS = preferredFPS
    }

    public nonisolated static func shouldAnimate(eligible: Bool, reduceMotion: Bool, paused: Bool) -> Bool {
        eligible && !reduceMotion && !paused
    }

    public nonisolated static func clampedFrameRate(minimum: Float, preferred: Float) -> (minimum: Float, maximum: Float, preferred: Float) {
        let clampedPreferred = preferred.isFinite ? max(1, preferred) : defaultPreferredFPS
        let rawMinimum = minimum.isFinite ? max(1, minimum) : defaultMinimumFPS
        let clampedMinimum = min(clampedPreferred, rawMinimum)
        return (clampedMinimum, clampedPreferred, clampedPreferred)
    }

    public var body: some View {
        BUIVisibleWork { eligible in
            let moving = Self.shouldAnimate(eligible: eligible, reduceMotion: reduceMotion, paused: paused)
            #if canImport(UIKit)
            ArcLayer(track: track, head: head, lineWidth: lineWidth, period: period, from: from, to: to, roundCap: roundCap,
                     moving: moving, minimumFPS: minimumFPS, preferredFPS: preferredFPS)
            #else
            SwiftUIArc(track: track, head: head, lineWidth: lineWidth, period: period, from: from, to: to, roundCap: roundCap,
                       moving: moving)
            #endif
        }
    }
}

#if canImport(UIKit)
private struct ArcLayer: UIViewRepresentable {
    var track: Color?
    var head: Color
    var lineWidth: CGFloat
    var period: Double
    var from: CGFloat
    var to: CGFloat
    var roundCap: Bool
    var moving: Bool
    var minimumFPS: Float
    var preferredFPS: Float

    func makeUIView(context: Context) -> SpinningArcView { SpinningArcView() }

    func updateUIView(_ view: SpinningArcView, context: Context) {
        // Resolved here, in the view's environment: a layer's CGColor has no light / dark of its own.
        view.configure(
            trackColor: track.map { $0.resolve(in: context.environment).cgColor },
            headColor: head.resolve(in: context.environment).cgColor,
            lineWidth: lineWidth,
            period: period,
            from: from,
            to: to,
            roundCap: roundCap,
            displayScale: context.environment.displayScale,
            moving: moving,
            minimumFPS: minimumFPS,
            preferredFPS: preferredFPS
        )
    }

    static func dismantleUIView(_ view: SpinningArcView, coordinator: ()) {
        view.stop()
    }
}

/// Core Animation backing view for `SpinningArc` on UIKit platforms.
public final class SpinningArcView: UIView {
    public static let animationKey = "spin"

    private struct MotionSpec: Equatable {
        var period: Double
        var minimumFPS: Float
        var preferredFPS: Float
    }

    private let trackLayer = CAShapeLayer()
    private let headLayer = CAShapeLayer()
    private var lineWidth: CGFloat = 1.5
    private var period: Double = 0.7
    private var minimumFPS: Float = SpinningArc.defaultMinimumFPS
    private var preferredFPS: Float = SpinningArc.defaultPreferredFPS
    private var moving = false
    private var activeMotion: MotionSpec?

    public var activeSpinAnimation: CABasicAnimation? {
        headLayer.animation(forKey: Self.animationKey) as? CABasicAnimation
    }

    public var isSpinning: Bool {
        activeSpinAnimation != nil
    }

    public override init(frame: CGRect) {
        super.init(frame: frame)
        isUserInteractionEnabled = false
        backgroundColor = .clear
        for layer in [trackLayer, headLayer] {
            layer.fillColor = nil
            self.layer.addSublayer(layer)
        }
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    public override func hitTest(_ point: CGPoint, with event: UIEvent?) -> UIView? { nil }

    public func configure(
        trackColor: CGColor?,
        headColor: CGColor,
        lineWidth: CGFloat,
        period: Double,
        from: CGFloat,
        to: CGFloat,
        roundCap: Bool,
        displayScale: CGFloat,
        moving: Bool,
        minimumFPS: Float = SpinningArc.defaultMinimumFPS,
        preferredFPS: Float = SpinningArc.defaultPreferredFPS
    ) {
        let widthChanged = self.lineWidth != lineWidth
        self.lineWidth = lineWidth
        self.period = period
        self.minimumFPS = minimumFPS
        self.preferredFPS = preferredFPS
        self.moving = moving

        CATransaction.begin()
        CATransaction.setDisableActions(true)
        trackLayer.strokeColor = trackColor
        trackLayer.lineWidth = lineWidth
        trackLayer.contentsScale = displayScale
        headLayer.strokeColor = headColor
        headLayer.lineWidth = lineWidth
        headLayer.lineCap = roundCap ? .round : .butt
        headLayer.strokeStart = from
        headLayer.strokeEnd = to
        headLayer.contentsScale = displayScale
        CATransaction.commit()

        if widthChanged {
            updateGeometry()
        }
        updateAnimation()
    }

    public override func layoutSubviews() {
        super.layoutSubviews()
        updateGeometry()
        updateAnimation()
    }

    /// Core Animation drops a layer's animations when its view leaves the window; a row scrolled back in turns again.
    public override func didMoveToWindow() {
        super.didMoveToWindow()
        updateAnimation()
    }

    public func stop() {
        moving = false
        activeMotion = nil
        headLayer.removeAnimation(forKey: Self.animationKey)
    }

    private func updateGeometry() {
        let side = min(bounds.width, bounds.height)
        guard side > 0 else { return }
        // Keep bounds/position separated from transform: never mutate `frame` on a layer that rotates.
        let local = CGRect(origin: .zero, size: CGSize(width: side, height: side))
        let center = CGPoint(x: bounds.midX, y: bounds.midY)
        let path = UIBezierPath(
            arcCenter: CGPoint(x: side / 2, y: side / 2),
            radius: max(0, (side - lineWidth) / 2),
            startAngle: 0,
            endAngle: .pi * 2,
            clockwise: true
        ).cgPath

        CATransaction.begin()
        CATransaction.setDisableActions(true)
        for sublayer in [trackLayer, headLayer] {
            sublayer.bounds = local
            sublayer.position = center
            sublayer.path = path
        }
        CATransaction.commit()
    }

    private func updateAnimation() {
        guard moving, window != nil, bounds.width > 0, bounds.height > 0, period.isFinite, period > 0 else {
            activeMotion = nil
            headLayer.removeAnimation(forKey: Self.animationKey)
            return
        }
        let fps = SpinningArc.clampedFrameRate(minimum: minimumFPS, preferred: preferredFPS)
        let spec = MotionSpec(period: period, minimumFPS: fps.minimum, preferredFPS: fps.preferred)
        if activeMotion == spec, headLayer.animation(forKey: Self.animationKey) != nil {
            return
        }
        let spin = CABasicAnimation(keyPath: "transform.rotation.z")
        spin.fromValue = 0
        spin.toValue = Double.pi * 2
        spin.duration = period
        spin.repeatCount = .infinity
        spin.isRemovedOnCompletion = false
        spin.preferredFrameRateRange = CAFrameRateRange(minimum: fps.minimum, maximum: fps.maximum, preferred: fps.preferred)
        headLayer.add(spin, forKey: Self.animationKey)
        activeMotion = spec
    }
}
#endif

/// The SwiftUI rotation, for platforms without UIKit.
private struct SwiftUIArc: View {
    var track: Color?
    var head: Color
    var lineWidth: CGFloat
    var period: Double
    var from: CGFloat
    var to: CGFloat
    var roundCap: Bool
    var moving: Bool
    @State private var turning = false

    var body: some View {
        ZStack {
            if let track { Circle().inset(by: lineWidth / 2).stroke(track, lineWidth: lineWidth) }
            Circle()
                .inset(by: lineWidth / 2)
                .trim(from: from, to: to)
                .stroke(head, style: StrokeStyle(lineWidth: lineWidth, lineCap: roundCap ? .round : .butt))
                .rotationEffect(.degrees(turning ? 360 : 0))
        }
        .onAppear { syncMotion(moving) }
        .onChange(of: moving) { _, now in syncMotion(now) }
    }

    private func syncMotion(_ active: Bool) {
        if active {
            guard !turning else { return }
            withAnimation(.linear(duration: period).repeatForever(autoreverses: false)) { turning = true }
        } else {
            var transaction = Transaction(animation: nil)
            transaction.disablesAnimations = true
            withTransaction(transaction) { turning = false }
        }
    }
}

/// The shimmer's bright band sweeping left to right across its frame forever (`buiShimmer`): on iOS a Core Animation
/// gradient layer, like `SpinningArc` and for the same reasons.
struct SweepBand: View {
    var color: Color
    var duration: Double

    var body: some View {
        #if canImport(UIKit)
        SweepLayer(color: color, duration: duration)
        #else
        SwiftUISweep(color: color, duration: duration)
        #endif
    }
}

#if canImport(UIKit)
private struct SweepLayer: UIViewRepresentable {
    var color: Color
    var duration: Double

    func makeUIView(context: Context) -> SweepView { SweepView() }

    func updateUIView(_ view: SweepView, context: Context) {
        view.color = UIColor(cgColor: color.resolve(in: context.environment).cgColor)
        view.duration = duration
        view.refresh()
    }
}

private final class SweepView: UIView {
    private let band = CAGradientLayer()
    var color: UIColor = .label
    var duration: Double = 1.4

    override init(frame: CGRect) {
        super.init(frame: frame)
        isUserInteractionEnabled = false
        backgroundColor = .clear
        band.startPoint = CGPoint(x: 0, y: 0.5)
        band.endPoint = CGPoint(x: 1, y: 0.5)
        band.locations = [0.35, 0.5, 0.65]
        layer.addSublayer(band)
        clipsToBounds = true
    }

    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    override func layoutSubviews() {
        super.layoutSubviews()
        refresh()
    }

    override func didMoveToWindow() {
        super.didMoveToWindow()
        refresh()
    }

    /// The band is twice the width; its centre runs from -0.5 w to 1.5 w (the site's background-position 150 % → -50 %).
    func refresh() {
        let w = bounds.width
        guard w > 0 else { return }
        band.colors = [color.withAlphaComponent(0).cgColor, color.cgColor, color.withAlphaComponent(0).cgColor]
        band.bounds = CGRect(x: 0, y: 0, width: w * 2, height: bounds.height)
        band.position = CGPoint(x: -0.5 * w, y: bounds.height / 2)
        band.removeAnimation(forKey: "sweep")
        guard window != nil else { return }
        let sweep = CABasicAnimation(keyPath: "position.x")
        sweep.fromValue = -0.5 * w
        sweep.toValue = 1.5 * w
        sweep.duration = duration
        sweep.repeatCount = .infinity
        sweep.isRemovedOnCompletion = false
        band.add(sweep, forKey: "sweep")
    }
}
#endif

private struct SwiftUISweep: View {
    var color: Color
    var duration: Double
    @State private var phase: CGFloat = 0

    var body: some View {
        GeometryReader { proxy in
            LinearGradient(stops: [.init(color: color.opacity(0), location: 0.35), .init(color: color, location: 0.5),
                                   .init(color: color.opacity(0), location: 0.65)],
                           startPoint: .leading, endPoint: .trailing)
                .frame(width: proxy.size.width * 2)
                .offset(x: proxy.size.width * (phase * 2 - 1.5))
        }
        .onAppear { withAnimation(.linear(duration: duration).repeatForever(autoreverses: false)) { phase = 1 } }
    }
}
