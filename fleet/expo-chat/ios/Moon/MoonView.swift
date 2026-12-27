import MetalKit
import UIKit

/// Still moons, for chips and rows.
@MainActor
enum MoonImage {
  private static let cache = NSCache<NSString, UIImage>()

  static func look(_ style: Style, detail: Double) -> MoonLook {
    let (light, dark) = colours(style)
    return MoonLook(light: light.doubles, dark: dark.doubles, detail: detail)
  }

  /// On a dark ground the lit side is moonlight and the rest a trace of it. On
  /// a light ground the moon is drawn in ink: the lit side is the accent.
  static func colours(_ style: Style) -> (light: UIColor, dark: UIColor) {
    let p = style.palette
    return style.isDark
      ? (p.accent.mixed(with: .white, 0.35), p.background.mixed(with: p.accent, 0.20))
      : (p.accent.mixed(with: .white, 0.12), p.background.mixed(with: p.accent, 0.22))
  }

  static func make(diameter: CGFloat, progress: Double, style: Style) -> UIImage {
    let scale = UIScreen.main.scale
    let side = max(Int((diameter * scale).rounded()), 4)
    let step = (min(max(progress, 0), 1) * 50).rounded() / 50
    let look = look(style, detail: diameter < 20 ? 0.3 : diameter < 48 ? 0.7 : 1)
    let key = "\(side)|\(step)|\(look)" as NSString
    if let image = cache.object(forKey: key) { return image }
    let bytes = MoonMath.pixels(size: side, phase: step, look: look)
    guard let provider = CGDataProvider(data: Data(bytes) as CFData),
      let picture = CGImage(
        width: side, height: side, bitsPerComponent: 8, bitsPerPixel: 32, bytesPerRow: side * 4,
        space: CGColorSpace(name: CGColorSpace.sRGB)!,
        bitmapInfo: CGBitmapInfo(rawValue: CGImageAlphaInfo.premultipliedLast.rawValue), provider: provider,
        decode: nil, shouldInterpolate: true, intent: .defaultIntent)
    else { return UIImage() }
    let image = UIImage(cgImage: picture, scale: scale, orientation: .up)
    cache.setObject(image, forKey: key)
    return image
  }
}

extension UIColor {
  fileprivate var doubles: (Double, Double, Double) {
    var r = CGFloat(0), g = r, b = r, a = r
    getRed(&r, green: &g, blue: &b, alpha: &a)
    return (Double(r), Double(g), Double(b))
  }
}

struct Presence: Equatable {
  enum State: String { case idle, thinking, writing, asking, away }
  enum Figure: String { case moon, orb }
  var state = State.idle
  var figure = Figure.moon
  var progress = 1.0
}

/// The one living thing in the chat.
///
/// - idle: the light drifts, slowly enough that one only notices later;
/// - thinking: the light goes round the ball, so the shadow sweeps over it;
/// - writing: each word that comes out makes it a little brighter;
/// - done: one soft pulse;
/// - asking: it breathes; away: a new moon.
///
/// With Reduce Motion it stands still and only its phase and light change.
@MainActor
final class MoonView: UIView {
  /// The view is larger than the ball by this much, for the light around it.
  static let room: CGFloat = 1.9

  private let metal = CAMetalLayer()
  private let still = UIImageView()
  private var pipeline: MTLRenderPipelineState?
  private var link: CADisplayLink?
  private var style: Style?
  private(set) var presence = Presence()

  private var last: CFTimeInterval = 0
  private var time = Double.random(in: 0..<20)
  private var phase = 1.0
  private var glow = 0.0
  private var target = 0.0
  private var sweep = 0.0
  private var sweeping = 0.0
  private var pulse: Double?

  override init(frame: CGRect) {
    super.init(frame: frame)
    isUserInteractionEnabled = false
    isAccessibilityElement = false
    metal.isOpaque = false
    metal.pixelFormat = .bgra8Unorm
    metal.framebufferOnly = true
    metal.device = MoonShader.device
    metal.presentsWithTransaction = false
    layer.addSublayer(metal)
    addSubview(still)
    MoonShader.whenReady { [weak self] made in
      guard let self else { return }
      self.pipeline = made
      self.still.isHidden = made != nil
      self.wake()
    }
    let centre = NotificationCenter.default
    centre.addObserver(self, selector: #selector(pause), name: UIApplication.didEnterBackgroundNotification, object: nil)
    centre.addObserver(self, selector: #selector(wake), name: UIApplication.willEnterForegroundNotification, object: nil)
  }

  required init?(coder: NSCoder) { nil }

  private var diameter: CGFloat { bounds.width / MoonView.room }

  override func layoutSubviews() {
    super.layoutSubviews()
    CATransaction.begin()
    CATransaction.setDisableActions(true)
    metal.frame = bounds
    let scale = window?.screen.scale ?? UIScreen.main.scale
    metal.contentsScale = scale
    let size = CGSize(width: bounds.width * scale, height: bounds.height * scale)
    if size.width >= 1, metal.drawableSize != size { metal.drawableSize = size }
    CATransaction.commit()
    let inset = (bounds.width - diameter) / 2
    still.frame = bounds.insetBy(dx: inset, dy: inset)
    drawStill()
    if link == nil { render() }
  }

  override func didMoveToWindow() {
    super.didMoveToWindow()
    window == nil ? pause() : wake()
  }

  func apply(_ new: Presence, style: Style) {
    let old = presence
    let first = self.style == nil
    self.style = style
    presence = new
    if first { phase = goal }
    if old.state == .writing, new.state == .idle { beat() }
    drawStill()
    wake()
  }

  /// Words came out: a little more light.
  func brighten(_ words: Int) {
    target = min(target + 0.10 * Double(words), 1)
    wake()
  }

  /// One soft pulse.
  func beat() { pulse = 0; wake() }

  private var goal: Double {
    presence.state == .away ? 0.04 : 0.12 + 0.88 * min(max(presence.progress, 0), 1)
  }

  private func drawStill() {
    guard !still.isHidden, let style, diameter > 2 else { return }
    still.image = MoonImage.make(diameter: diameter, progress: goal, style: style)
  }

  // MARK: Frames

  @objc func pause() {
    link?.invalidate()
    link = nil
  }

  @objc func wake() {
    guard link == nil, window != nil, pipeline != nil, style != nil else { return }
    last = 0
    let link = CADisplayLink(target: Beat(self), selector: #selector(Beat.tick(_:)))
    link.add(to: .main, forMode: .common)
    self.link = link
    setPace()
  }

  /// Full speed while something happens, half of it for the slow drift.
  private func setPace() {
    let busy = presence.state == .thinking || presence.state == .writing || pulse != nil || glow > 0.03
    let rate: Float = busy ? 60 : 24
    guard link?.preferredFrameRateRange.preferred != rate else { return }
    link?.preferredFrameRateRange = CAFrameRateRange(minimum: busy ? 30 : 15, maximum: rate, preferred: rate)
  }

  fileprivate func tick(_ link: CADisplayLink) {
    let dt = last == 0 ? 1.0 / 60 : min(link.timestamp - last, 0.1)
    last = link.timestamp
    let calm = style?.reduceMotion ?? false
    if !calm { time += dt }

    phase += (goal - phase) * (1 - exp(-dt * 3))
    target *= exp(-dt * 2.2)
    var wanted = target
    if presence.state == .asking, !calm { wanted = 0.30 + 0.22 * sin(time * 2.1) }
    if presence.state == .thinking { wanted = max(wanted, 0.22) }
    if let p = pulse {
      let next = p + dt / 1.1
      pulse = next >= 1 ? nil : next
      wanted = max(wanted, pow(sin(Double.pi * min(next, 1)), 2) * 0.95)
    }
    glow += (wanted - glow) * (1 - exp(-dt * 9))

    // The sweep gathers speed and, when the thinking ends, runs out to a whole
    // turn: the shadow never jumps back.
    let turning = presence.state == .thinking && !calm
    sweeping += ((turning ? 1 : 0) - sweeping) * (1 - exp(-dt * 2.5))
    let round = 2 * Double.pi
    if turning {
      sweep += dt * 2.3 * sweeping
      if sweep > round { sweep -= round }
    } else if sweep > 0 {
      let left = round - sweep
      sweep += max(dt * 2.3 * sweeping, left * (1 - exp(-dt * 3.2)))
      if left < 0.004 { sweep = 0 }
    }
    setPace()
    render()
    if calm, abs(goal - phase) < 0.002, glow < 0.004, pulse == nil, target < 0.004, presence.state != .thinking { pause() }
  }

  private func render() {
    guard let pipeline, let style, bounds.width >= 1, UIApplication.shared.applicationState != .background,
      let drawable = metal.nextDrawable(), let buffer = MoonShader.queue?.makeCommandBuffer()
    else { return }
    let pass = MTLRenderPassDescriptor()
    pass.colorAttachments[0].texture = drawable.texture
    pass.colorAttachments[0].loadAction = .clear
    pass.colorAttachments[0].clearColor = MTLClearColor(red: 0, green: 0, blue: 0, alpha: 0)
    pass.colorAttachments[0].storeAction = .store
    guard let encoder = buffer.makeRenderCommandEncoder(descriptor: pass) else { return }
    let (light, dark) = MoonImage.colours(style)
    let l = light.doubles, d = dark.doubles
    let radius = Double(diameter / 2 * metal.contentsScale)
    var frame = MoonFrame(
      light: SIMD4(Float(l.0), Float(l.1), Float(l.2), style.isDark ? 1 : 0.7),
      dark: SIMD4(Float(d.0), Float(d.1), Float(d.2), 1),
      state: SIMD4(Float(phase), Float(time), Float(glow), diameter < 48 ? 0.75 : 1),
      shape: SIMD4(presence.figure == .orb ? 1 : 0, Float(MoonView.room), Float(1 / max(radius, 1)), Float(sweep)))
    encoder.setRenderPipelineState(pipeline)
    encoder.setVertexBytes(&frame, length: MemoryLayout<MoonFrame>.stride, index: 0)
    encoder.setFragmentBytes(&frame, length: MemoryLayout<MoonFrame>.stride, index: 0)
    encoder.drawPrimitives(type: .triangle, vertexStart: 0, vertexCount: 3)
    encoder.endEncoding()
    buffer.present(drawable)
    buffer.commit()
  }

  /// A display link holds its target; this keeps it from holding the view.
  private final class Beat: NSObject {
    weak var moon: MoonView?
    init(_ moon: MoonView) { self.moon = moon }
    @MainActor @objc func tick(_ link: CADisplayLink) {
      guard let moon else { return link.invalidate() }
      moon.tick(link)
    }
  }
}
