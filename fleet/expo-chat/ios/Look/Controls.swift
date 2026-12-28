import UIKit

/// The one curve of this chat: quick to answer, no overshoot one could count.
@MainActor
enum Motion {
  static func spring(
    _ style: Style, _ duration: TimeInterval = 0.42, damping: CGFloat = 0.82, delay: TimeInterval = 0,
    _ changes: @escaping () -> Void, done: ((Bool) -> Void)? = nil
  ) {
    if style.reduceMotion {
      // Things are in their new place at once; only light and colour fade.
      UIView.animate(withDuration: 0.2, delay: 0, options: [.allowUserInteraction, .beginFromCurrentState], animations: changes, completion: done)
      return
    }
    UIView.animate(
      withDuration: duration, delay: delay, usingSpringWithDamping: damping, initialSpringVelocity: 0,
      options: [.allowUserInteraction, .beginFromCurrentState], animations: changes, completion: done)
  }

  /// For places and sizes: with Reduce Motion they are the new ones at once,
  /// even where the caller is itself within an animation.
  static func move(_ style: Style, _ duration: TimeInterval = 0.42, _ changes: @escaping () -> Void) {
    if style.reduceMotion { UIView.performWithoutAnimation(changes) } else { spring(style, duration, changes) }
  }
}

/// A tick that is drawn, not shown.
@MainActor
final class Tick: UIView {
  private let shape = CAShapeLayer()

  init(side: CGFloat, colour: UIColor, line: CGFloat = 2) {
    super.init(frame: CGRect(x: 0, y: 0, width: side, height: side))
    isUserInteractionEnabled = false
    let path = UIBezierPath()
    path.move(to: CGPoint(x: side * 0.16, y: side * 0.54))
    path.addLine(to: CGPoint(x: side * 0.40, y: side * 0.77))
    path.addLine(to: CGPoint(x: side * 0.85, y: side * 0.27))
    shape.path = path.cgPath
    shape.fillColor = nil
    shape.lineWidth = line
    shape.lineCap = .round
    shape.lineJoin = .round
    shape.strokeColor = colour.cgColor
    layer.addSublayer(shape)
  }

  required init?(coder: NSCoder) { nil }

  /// Another colour, after a while.
  func turn(_ colour: UIColor, after delay: TimeInterval, _ duration: TimeInterval) {
    let old = shape.strokeColor
    CATransaction.begin()
    CATransaction.setDisableActions(true)
    shape.strokeColor = colour.cgColor
    CATransaction.commit()
    let fade = CABasicAnimation(keyPath: "strokeColor")
    fade.fromValue = old
    fade.toValue = colour.cgColor
    fade.duration = duration
    fade.beginTime = CACurrentMediaTime() + delay
    fade.fillMode = .backwards
    shape.add(fade, forKey: "turn")
  }

  func draw(after delay: TimeInterval = 0) {
    guard !UIAccessibility.isReduceMotionEnabled else { return }
    let stroke = CABasicAnimation(keyPath: "strokeEnd")
    stroke.fromValue = 0
    stroke.toValue = 1
    stroke.duration = 0.28
    stroke.beginTime = CACurrentMediaTime() + delay
    stroke.fillMode = .backwards
    stroke.timingFunction = CAMediaTimingFunction(name: .easeOut)
    shape.add(stroke, forKey: "draw")
  }
}

/// Words change like a counter: the old ones leave upwards, the new ones come
/// from below. The numbers are in README.md, "Movement".
@MainActor
enum Roll {
  static func out(_ view: UIView, height: CGFloat, _ style: Style, done: @escaping () -> Void) {
    UIView.animate(withDuration: 0.2, delay: 0, options: [.curveEaseIn, .allowUserInteraction]) {
      view.alpha = 0
      if !style.reduceMotion { view.transform = CGAffineTransform(translationX: 0, y: -0.7 * height) }
    } completion: { _ in done() }
  }

  static func `in`(_ view: UIView, height: CGFloat, _ style: Style) {
    view.alpha = 0
    if !style.reduceMotion { view.transform = CGAffineTransform(translationX: 0, y: 0.8 * height) }
    Motion.spring(style, 0.34) {
      view.alpha = 1
      view.transform = .identity
    }
  }
}

extension UIView {
  /// Uncovers the view from left to right.
  @MainActor
  func uncover(_ style: Style, after delay: TimeInterval, _ duration: TimeInterval, done: (() -> Void)? = nil) {
    let cover = UIView(frame: CGRect(x: -4, y: -4, width: 0, height: bounds.height + 8))
    cover.backgroundColor = .black
    mask = cover
    Motion.spring(style, duration, delay: delay) {
      cover.frame.size.width = self.bounds.width + 8
    } done: { [weak self] _ in
      self?.mask = nil
      done?()
    }
  }
}

/// The movement in which a sent text becomes a bubble and all else makes room.
enum SendCurve {
  static let time = 0.42

  /// cubic-bezier(0.2, 0.9, 0.25, 1) at `x`, 0 to 1.
  static func at(_ x: Double) -> CGFloat {
    if x <= 0 { return 0 }
    if x >= 1 { return 1 }
    func bezier(_ a: Double, _ b: Double, _ t: Double) -> Double {
      let u = 1 - t
      return 3 * u * u * t * a + 3 * u * t * t * b + t * t * t
    }
    var low = 0.0, high = 1.0
    for _ in 0..<24 {
      let middle = (low + high) / 2
      if bezier(0.2, 0.25, middle) < x { low = middle } else { high = middle }
    }
    return CGFloat(bezier(0.9, 1, (low + high) / 2))
  }
}

@MainActor
enum Haptic {
  static func send() { UIImpactFeedbackGenerator(style: .soft).impactOccurred(intensity: 0.9) }
  static func approve() { UIImpactFeedbackGenerator(style: .medium).impactOccurred() }
  static func arrival() { UIImpactFeedbackGenerator(style: .light).impactOccurred(intensity: 0.7) }
}

/// Gives way a little under the finger.
@MainActor
class PressControl: UIControl {
  var pressScale: CGFloat = 0.97
  var onTap: (() -> Void)?
  /// Where the finger went down; nil for a tap without one.
  private(set) var touched: CGPoint?
  /// It is on its way out: the finger that lifts does not light it up again.
  var leaves = false

  override init(frame: CGRect) {
    super.init(frame: frame)
    isAccessibilityElement = true
    accessibilityTraits = .button
    addAction(UIAction { [weak self] _ in self?.onTap?() }, for: .touchUpInside)
    addInteraction(UIPointerInteraction(delegate: nil))
  }

  required init?(coder: NSCoder) { nil }

  override func beginTracking(_ touch: UITouch, with event: UIEvent?) -> Bool {
    touched = touch.location(in: self)
    return super.beginTracking(touch, with: event)
  }

  override var isHighlighted: Bool {
    didSet {
      guard isHighlighted != oldValue else { return }
      let down = isHighlighted
      UIView.animate(
        withDuration: down ? 0.12 : 0.35, delay: 0, usingSpringWithDamping: down ? 1 : 0.6, initialSpringVelocity: 0,
        options: [.allowUserInteraction, .beginFromCurrentState]
      ) { self.pressed(down) }
    }
  }

  func pressed(_ down: Bool) {
    guard !leaves else { return }
    if !UIAccessibility.isReduceMotionEnabled { transform = down ? CGAffineTransform(scaleX: pressScale, y: pressScale) : .identity }
    alpha = down ? 0.8 : 1
  }
}

/// A button with words. The main one is filled, the others are quiet.
@MainActor
final class WordButton: PressControl {
  private let label = UILabel()
  private let spinner = UIActivityIndicatorView(style: .medium)
  private let style: Style
  let main: Bool

  init(_ title: String, main: Bool, style: Style) {
    self.style = style
    self.main = main
    super.init(frame: .zero)
    label.text = title
    label.font = style.font(.medium)
    label.numberOfLines = 0
    label.textAlignment = .center
    label.textColor = main ? style.palette.onAccent : style.palette.text
    backgroundColor = main ? style.palette.accent : .clear
    layer.cornerCurve = .continuous
    spinner.color = label.textColor
    addSubview(label)
    addSubview(spinner)
    accessibilityLabel = title
  }

  required init?(coder: NSCoder) { nil }

  var busy = false {
    didSet {
      busy ? spinner.startAnimating() : spinner.stopAnimating()
      label.alpha = busy ? 0 : 1
      isUserInteractionEnabled = !busy
    }
  }

  override var isEnabled: Bool {
    didSet {
      accessibilityTraits = isEnabled ? .button : [.button, .notEnabled]
      guard main else { alpha = isEnabled ? 1 : 0.45; return }
      UIView.animate(withDuration: 0.2) {
        self.backgroundColor = self.isEnabled ? self.style.palette.accent : self.style.palette.text.withAlphaComponent(0.08)
        self.label.textColor = self.isEnabled ? self.style.palette.onAccent : self.style.palette.muted
      }
    }
  }

  private var side: CGFloat { 18 }

  override func sizeThatFits(_ size: CGSize) -> CGSize {
    let text = label.sizeThatFits(CGSize(width: max(size.width - side * 2, 40), height: .greatestFiniteMagnitude))
    return CGSize(width: ceil(text.width) + side * 2, height: max(ceil(text.height) + style.space(16), 44))
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    label.frame = bounds.insetBy(dx: side, dy: 0)
    spinner.center = CGPoint(x: bounds.midX, y: bounds.midY)
    layer.cornerRadius = min(bounds.height / 2, 22)
  }

  /// Side by side where they fit, else one below the other.
  static func arrange(_ buttons: [WordButton], width: CGFloat, place: Bool, at origin: CGPoint = .zero) -> CGFloat {
    guard !buttons.isEmpty else { return 0 }
    let gap: CGFloat = 4
    let sizes = buttons.map { $0.sizeThatFits(CGSize(width: width, height: .greatestFiniteMagnitude)) }
    let total = sizes.reduce(0) { $0 + $1.width } + gap * CGFloat(buttons.count - 1)
    if total <= width {
      let height = sizes.map(\.height).max() ?? 44
      let extra = buttons.count > 1 ? (width - total) / CGFloat(buttons.count) : 0
      var x = origin.x
      for (button, size) in zip(buttons, sizes) where place {
        button.frame = CGRect(x: x, y: origin.y, width: size.width + extra, height: height)
        x += size.width + extra + gap
      }
      return height
    }
    var y = origin.y
    for (button, size) in zip(buttons, sizes) {
      if place { button.frame = CGRect(x: origin.x, y: y, width: width, height: size.height) }
      y += size.height + gap
    }
    return y - gap - origin.y
  }
}

/// Text of one kind, laid out by TextLayout, as a view that is easy to place.
@MainActor
final class TextBox {
  let layout: TextLayout
  private(set) weak var canvas: TextCanvas?

  init(_ text: NSAttributedString, width: CGFloat, lines: Int = 0) {
    layout = TextLayout(text, width: max(width, 1), lines: lines)
  }

  var size: CGSize { layout.size }

  @discardableResult
  func put(in view: UIView, x: CGFloat, y: CGFloat, visible: CGRect? = nil) -> TextCanvas {
    let made = canvas ?? TextCanvas(layout)
    made.frame = CGRect(x: x, y: y, width: layout.size.width, height: layout.size.height)
    if made.superview !== view { view.addSubview(made) }
    made.show(visible ?? made.bounds)
    canvas = made
    return made
  }
}

/// Glass where the system has it, blur where not, plain where the person has
/// asked for less transparency.
@MainActor
final class Glass: UIView {
  private let effect = UIVisualEffectView()
  private let tint = UIView()
  private var isGlass = false
  private(set) var radius: CGFloat = 0
  var content: UIView { effect.contentView }

  init(interactive: Bool = false) {
    super.init(frame: .zero)
    wantsTouch = interactive
    addSubview(effect)
    effect.contentView.addSubview(tint)
    tint.isUserInteractionEnabled = false
  }

  private var wantsTouch = false

  required init?(coder: NSCoder) { nil }

  func apply(_ style: Style) {
    layer.shadowOpacity = 0
    isGlass = false
    if style.reduceTransparency {
      effect.effect = nil
      tint.backgroundColor = style.palette.raised
      effect.layer.borderWidth = 1 / UIScreen.main.scale
      effect.layer.borderColor = style.palette.line.cgColor
      return
    }
    #if compiler(>=6.2)
    if #available(iOS 26.0, *), NSClassFromString("UIGlassEffect") != nil {
      let glass = UIGlassEffect(style: .regular)
      glass.isInteractive = wantsTouch
      effect.effect = glass
      effect.layer.borderWidth = 0
      tint.backgroundColor = .clear
      isGlass = true
      return
    }
    #endif
    effect.effect = UIBlurEffect(style: .systemThinMaterial)
    tint.backgroundColor = style.palette.glass
    effect.layer.borderWidth = 1 / UIScreen.main.scale
    effect.layer.borderColor = style.palette.text.withAlphaComponent(style.isDark ? 0.10 : 0.07).cgColor
    layer.shadowColor = UIColor.black.cgColor
    layer.shadowOpacity = style.isDark ? 0.30 : 0.08
    layer.shadowRadius = 18
    layer.shadowOffset = CGSize(width: 0, height: 6)
  }

  func round(_ radius: CGFloat) {
    self.radius = radius
    #if compiler(>=6.2)
    if #available(iOS 26.0, *), isGlass {
      effect.cornerConfiguration = .corners(radius: .fixed(radius))
      return
    }
    #endif
    effect.layer.cornerRadius = radius
    effect.layer.cornerCurve = .continuous
    effect.clipsToBounds = true
    setNeedsLayout()
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    effect.frame = bounds
    tint.frame = bounds
    if layer.shadowOpacity > 0 { layer.shadowPath = UIBezierPath(roundedRect: bounds, cornerRadius: radius).cgPath }
  }
}
