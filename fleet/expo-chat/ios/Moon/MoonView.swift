import MetalKit
import UIKit

/// Still moons, for chips and rows.
@MainActor
enum MoonImage {
  private static let cache = NSCache<NSString, UIImage>()

  static func make(diameter: CGFloat, progress: Double, tint: Double? = nil, style: Style) -> UIImage {
    let scale = UIScreen.main.scale
    let side = max(Int((diameter * scale).rounded()), 4)
    let step = (min(max(progress, 0), 1) * 50).rounded() / 50
    // At rest a small one is two clean shapes.
    let soft = diameter >= 28
    let look = style.moon(at: tint ?? progress)
    let surface = style.surface
    let key = "\(side)|\(step)|\(soft)|\(look)|\(surface == nil ? "" : style.moonPicture ?? "")" as NSString
    if let image = cache.object(forKey: key) { return image }
    let bytes = MoonMath.pixels(size: side, phase: step, soft: soft, look: look, map: surface?.map, falloff: MoonMath.terminator(diameter: Double(diameter)))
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

struct Presence: Equatable {
  enum State: String { case idle, thinking, writing, asking, away }
  enum Figure: String { case moon, orb }
  var state = State.idle
  var figure = Figure.moon
  var progress = 1.0
  var label: String?

  init() {}

  init(_ j: JSON) {
    state = State(rawValue: Reader.string(j["state"])) ?? .idle
    figure = Figure(rawValue: Reader.string(j["figure"])) ?? .moon
    progress = min(max(Reader.number(j["progress"]) ?? 1, 0), 1)
    label = j["label"] as? String
  }
}

/// The one living thing in the chat. What it does in which state is a table in
/// README.md, "The figure"; the light only ever goes on, never back.
///
/// With Reduce Motion it stands still and only its phase and light change.
@MainActor
final class MoonView: UIView {
  /// The view is larger than the ball by this much, for the light around it.
  static let room: CGFloat = 2

  private let metal = CAMetalLayer()
  private let still = UIImageView()
  private var pipeline: MTLRenderPipelineState?
  private var link: CADisplayLink?
  private var style: Style?
  private(set) var presence = Presence()

  private var last: CFTimeInterval = 0
  private var time = 0.0
  /// Since the present state began.
  private var since = 0.0
  private var angle = Double.pi
  private var speed = 0.0
  private var goal = Double.pi
  private var glow = 0.42
  private var flash = 0.0
  private var tone = 0.0
  private var ring: Double?
  private weak var circling: CALayer?
  /// `far` as it is drawn: it follows, so that a colour never jumps.
  private var hue = 1.0
  /// How much of the app's picture is seen: when it comes late it fades in over the computed moon.
  private var share = 0.0
  /// Half the width of the terminator under the picture. It follows the size, so that it never jumps.
  private var edge = MoonMath.falloff
  /// Something of this moon is on the screen.
  private var shown = false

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
      self.pipeline = made?.moon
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
    let size = CGSize(width: (bounds.width * scale).rounded(), height: (bounds.height * scale).rounded())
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

  /// How far the thing is that it stands for: its colours come from this, not
  /// from the phase it turns through.
  private var far: Double { presence.figure == .orb ? 1 : presence.progress }

  private var home: Double {
    presence.state == .away ? 0 : MoonMath.angle(presence.figure == .orb ? 1 : presence.progress)
  }

  private static let brightness: [Presence.State: Double] = [.idle: 0.42, .thinking: 0.6, .writing: 0.62, .asking: 0.5, .away: 0]

  func apply(_ new: Presence, style: Style) {
    let old = presence
    // Until it has been drawn once there is nothing to move from.
    let first = self.style == nil || time == 0
    self.style = style
    guard first || new.state != old.state || new.progress != old.progress || new.figure != old.figure else {
      drawStill()
      return wake()
    }
    presence = new
    since = 0
    if first { angle = home; hue = far }
    let turn = 2 * Double.pi
    let to = new.state == .writing ? MoonMath.angle(0.72) : home
    goal = to + turn * ((angle - to - 0.2) / turn).rounded(.up)
    if new.state == .idle, old.state == .writing || old.state == .thinking {
      flash = 1
      ring = style.reduceMotion ? nil : 0
    }
    drawStill()
    wake()
  }

  /// The app's picture of the surface is there now, or is not waited for any more.
  func surfaceCame() {
    drawStill()
    wake()
  }

  /// The orb has no surface, and does not wait for one.
  private var waits: Bool { presence.figure == .moon && (style?.awaitsSurface ?? false) }
  private var texture: MTLTexture? { presence.figure == .moon ? style?.surface?.texture : nil }

  /// Words came out: a little more light.
  func brighten() {
    if presence.state == .writing { flash = min(flash + 0.5, 1) }
    wake()
  }

  private func drawStill() {
    guard !still.isHidden, !waits, let style, diameter > 2 else { return }
    still.image = MoonImage.make(diameter: diameter, progress: MoonMath.phase(home), tint: far, style: style)
  }

  /// Another step: a light goes once around it.
  func orbit() {
    guard let style, !style.reduceMotion, style.aurora.count >= 3, window != nil else { return }
    circling?.removeFromSuperlayer()
    let radius = diameter / 2 + 5 + 1
    let side = (radius + 2) * 2
    let light = CAGradientLayer()
    light.type = .conic
    light.frame = CGRect(x: bounds.midX - side / 2, y: bounds.midY - side / 2, width: side, height: side)
    light.startPoint = CGPoint(x: 0.5, y: 0.5)
    light.endPoint = CGPoint(x: 0.5, y: 0)
    let c = style.aurora.map { UIColor(red: CGFloat($0.r), green: CGFloat($0.g), blue: CGFloat($0.b), alpha: 1) }
    light.colors = [c[0].withAlphaComponent(0), c[0].withAlphaComponent(0), c[0], c[1], c[2], c[2].withAlphaComponent(0)].map(\.cgColor)
    light.locations = [0, 0.3, 0.6, 0.8, 0.98, 1]
    let line = CAShapeLayer()
    line.path = UIBezierPath(ovalIn: CGRect(x: 2, y: 2, width: radius * 2, height: radius * 2)).cgPath
    line.fillColor = nil
    line.strokeColor = UIColor.black.cgColor
    line.lineWidth = 2
    light.mask = line
    light.opacity = 0
    layer.addSublayer(light)
    circling = light
    let turn = CABasicAnimation(keyPath: "transform.rotation.z")
    turn.fromValue = 0
    turn.toValue = 370 * Double.pi / 180
    turn.duration = 0.5
    turn.timingFunction = CAMediaTimingFunction(name: .easeInEaseOut)
    let seen = CAKeyframeAnimation(keyPath: "opacity")
    seen.values = [0, 1, 1, 0]
    seen.keyTimes = [0, 0.2, 0.65, 1]
    seen.duration = 0.5
    light.add(turn, forKey: "turn")
    light.add(seen, forKey: "seen")
    DispatchQueue.main.asyncAfter(deadline: .now() + 0.55) { light.removeFromSuperlayer() }
  }

  // MARK: Frames

  /// Nothing is drawn while it cannot be seen.
  var isAsleep = false { didSet { isAsleep ? pause() : wake() } }

  @objc func pause() {
    link?.invalidate()
    link = nil
  }

  @objc func wake() {
    guard link == nil, !isAsleep, window != nil, pipeline != nil, style != nil else { return }
    last = 0
    let link = CADisplayLink(target: Beat(self), selector: #selector(Beat.tick(_:)))
    link.add(to: .main, forMode: .common)
    self.link = link
    setPace()
  }

  /// Full speed while something happens, less for the slow drift.
  private func setPace() {
    let busy = presence.state == .thinking || presence.state == .writing || ring != nil || flash > 0.03 || abs(speed) > 0.2
    let rate: Float = busy ? 60 : 30
    guard link?.preferredFrameRateRange.preferred != rate else { return }
    link?.preferredFrameRateRange = CAFrameRateRange(minimum: busy ? 30 : 15, maximum: rate, preferred: rate)
  }

  fileprivate func tick(_ link: CADisplayLink) {
    let dt = last == 0 ? 1.0 / 60 : min(link.timestamp - last, 0.05)
    last = link.timestamp
    let calm = style?.reduceMotion ?? false
    if calm {
      angle = presence.state == .thinking ? .pi / 2 : presence.state == .writing ? MoonMath.angle(0.8) : home
      speed = 0
    } else {
      time += dt
      since += dt
      if presence.state == .thinking {
        speed += (2 * Double.pi / 3 - speed) * min(1, dt * 5)
      } else {
        let drift = presence.state == .idle && presence.figure == .moon ? 0.04 + 0.09 * sin(since / 5.2 * .pi) : 0
        speed += ((goal + drift - angle) * 22 - speed * 9.4) * dt
      }
      angle += speed * dt
    }
    hue += (far - hue) * min(1, dt * 5)
    flash *= exp(-dt * 3.2)
    let base = MoonView.brightness[presence.state] ?? 0.42
    let wanted = base + (1 - base) * (presence.state == .away ? 0 : flash)
    glow += (wanted - glow) * min(1, dt * 9)
    let toned: Double = presence.state == .asking ? 1 : 0
    tone += (toned - tone) * min(1, dt * 7)
    let soft = MoonMath.terminator(diameter: Double(diameter))
    edge += (soft - edge) * min(1, dt * 5)
    if share < 1, texture != nil { share = min(share + dt / 0.3, 1) }
    if let at = ring { ring = at + dt / 0.9 >= 1 ? nil : at + dt / 0.9 }
    setPace()
    render()
    if calm, abs(soft - edge) < 0.002, abs(wanted - glow) < 0.004, flash < 0.004, abs(toned - tone) < 0.01, abs(far - hue) < 0.002, ring == nil, texture == nil || share == 1 {
      pause()
    }
  }

  private func render() {
    guard !waits, let pipeline, let style, bounds.width >= 1, UIApplication.shared.applicationState != .background,
      let drawable = metal.nextDrawable(), let buffer = MoonShader.queue?.makeCommandBuffer()
    else { return }
    let pass = MTLRenderPassDescriptor()
    pass.colorAttachments[0].texture = drawable.texture
    pass.colorAttachments[0].loadAction = .clear
    pass.colorAttachments[0].clearColor = MTLClearColor(red: 0, green: 0, blue: 0, alpha: 0)
    pass.colorAttachments[0].storeAction = .store
    guard let encoder = buffer.makeRenderCommandEncoder(descriptor: pass) else { return }
    let look = style.moon(at: hue)
    func four(_ t: MoonLook.Tint, _ last: Double = 1) -> SIMD4<Float> {
      SIMD4(Float(t.r), Float(t.g), Float(t.b), Float(last))
    }
    let turn = 2 * Double.pi
    let turned = angle - turn * (angle / turn).rounded(.down)
    let radius = Double(diameter / 2 * metal.contentsScale)
    // Quick at first, then slower: 1 - (1 - t)^4.
    let out = ring.map { 1 - pow(1 - $0, 4) } ?? 0
    let texture = self.texture
    if texture == nil { share = 0 } else if !shown { share = 1 }
    if !shown || link == nil { edge = MoonMath.terminator(diameter: Double(diameter)) }
    var frame = MoonFrame(
      night: four(look.night), shine: four(look.shine), light: four(look.light), limb: four(look.limb),
      relief: four(look.relief), halo: four(look.halo), tone: four(style.palette.waiting.tint, tone),
      state: SIMD4(Float(MoonMath.phase(turned)), turned > .pi ? -1 : 1, Float(glow), diameter >= 56 ? 1 : 0),
      shape: SIMD4(presence.figure == .orb ? 1 : 0, Float(MoonView.room), Float(1 / max(radius, 1)), Float(time)),
      ring: SIMD4(Float(1 + 0.7 * out), Float(ring == nil ? 0 : 0.5 * (1 - out)), Float(edge), 0),
      surface: SIMD4(
        Float(share), Float(look.veil), Float(Double(metal.contentsScale) / max(radius, 1)),
        Float(Double(texture?.width ?? 1) / 2 / max(radius, 1))))
    encoder.setRenderPipelineState(pipeline)
    encoder.setVertexBytes(&frame, length: MemoryLayout<MoonFrame>.stride, index: 0)
    encoder.setFragmentBytes(&frame, length: MemoryLayout<MoonFrame>.stride, index: 0)
    encoder.setFragmentTexture(texture ?? MoonShader.blank, index: 0)
    encoder.drawPrimitives(type: .triangle, vertexStart: 0, vertexCount: 3)
    encoder.endEncoding()
    buffer.present(drawable)
    buffer.commit()
    shown = true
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
