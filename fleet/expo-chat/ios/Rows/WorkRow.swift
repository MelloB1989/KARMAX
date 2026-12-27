import UIKit

/// What the agent does: one quiet line that changes, with the time it takes.
/// When it is over the line says how long it took; a tap opens the steps.
@MainActor
final class WorkRow: Row {
  private var open = false
  private weak var made: WorkView?
  private var clock: Timer?

  private var parts: (steps: [WorkStep], since: Double, seconds: Double?) {
    guard case .work(let steps, let since, let seconds) = item.content else { return ([], 0, 0) }
    return (steps, since, seconds)
  }

  private var over: Bool { parts.seconds != nil }

  private var headHeight: CGFloat { style.line(.body) }

  /// "12 s", "2 min", "1 h 5 min".
  static func time(_ seconds: Double, words: JSON) -> String {
    func fill(_ key: String, _ n: Int) -> String {
      Reader.string(words[key]).replacingOccurrences(of: "{n}", with: "\(n)")
    }
    let s = max(Int(seconds), 0)
    if s < 60 { return fill("seconds", s) }
    if s < 3600 { return fill("minutes", s / 60) }
    let minutes = (s % 3600) / 60
    return fill("hours", s / 3600) + (minutes > 0 ? " " + fill("minutes", minutes) : "")
  }

  private var headline: (text: String, time: String) {
    let (steps, since, seconds) = parts
    if let seconds {
      let line = Reader.string(words[steps.count == 1 ? "workedOne" : "worked"])
      return (
        line.replacingOccurrences(of: "{time}", with: WorkRow.time(seconds, words: words))
          .replacingOccurrences(of: "{n}", with: "\(steps.count)"), ""
      )
    }
    let now = Date().timeIntervalSince1970 - since / 1000
    let current = steps.last { $0.state == .running } ?? steps.last
    return (current?.label ?? "", now >= 1 ? WorkRow.time(now, words: words) : "")
  }

  override var plain: String {
    ([headline.text] + parts.steps.map { [$0.label, $0.detail].compactMap { $0 }.joined(separator: "  ") }).joined(separator: "\n")
  }

  override func changed(from old: Item) {
    count()
    made?.head.show(headline.text, time: headline.time, running: !over, open: open)
    if open {
      made?.setSteps(parts.steps, open: true)
      resize(animated: true)
    }
  }

  override func layout(_ width: CGFloat) -> CGFloat {
    headHeight + (open ? WorkView.height(parts.steps, style: style) : 0)
  }

  override func estimate(_ width: CGFloat) -> CGFloat { headHeight }

  override func makeView() -> UIView {
    let view = WorkView(frame: CGRect(x: 0, y: 0, width: width, height: height ?? 0), style: style, head: headHeight)
    view.head.show(headline.text, time: headline.time, running: !over, open: open, animated: false)
    view.head.accessibilityHint = Reader.string(words[open ? "hideSteps" : "showSteps"])
    view.setSteps(parts.steps, open: open)
    view.head.onTap = { [weak self] in self?.toggle() }
    view.indent = indent
    made = view
    count()
    return view
  }

  private func toggle() {
    guard !parts.steps.isEmpty else { return }
    open.toggle()
    made?.setSteps(parts.steps, open: open)
    made?.head.show(headline.text, time: headline.time, running: !over, open: open)
    made?.head.accessibilityHint = Reader.string(words[open ? "hideSteps" : "showSteps"])
    resize(animated: true)
  }

  private func count() {
    clock?.invalidate()
    clock = nil
    guard !over, made != nil else { return }
    let timer = Timer(timeInterval: 0.5, repeats: true) { [weak self] timer in
      MainActor.assumeIsolated {
        guard let self, !self.over else { return timer.invalidate() }
        self.made?.head.set(time: self.headline.time)
      }
    }
    RunLoop.main.add(timer, forMode: .common)
    clock = timer
  }

  override func willDrop() {
    clock?.invalidate()
    clock = nil
  }

  /// The figure stands at the beginning of this line while it is the last one
  /// and still going on; the words make room for it.
  var indent: CGFloat = 0 {
    didSet {
      guard indent != oldValue else { return }
      made?.indent = indent
    }
  }

  var runs: Bool { !over }
  var headMiddle: CGFloat { headHeight / 2 }
}

@MainActor
private final class WorkView: UIView {
  let head: WorkHead
  private let list = UIView()
  private let style: Style
  private let headHeight: CGFloat
  var indent: CGFloat = 0 {
    didSet {
      setNeedsLayout()
      if window != nil { Motion.spring(style, 0.4) { self.layoutIfNeeded() } }
    }
  }
  private var shown: [WorkStep] = []

  init(frame: CGRect, style: Style, head height: CGFloat) {
    self.style = style
    headHeight = height
    head = WorkHead(style: style)
    super.init(frame: frame)
    clipsToBounds = false
    list.clipsToBounds = true
    addSubview(list)
    addSubview(head)
  }

  required init?(coder: NSCoder) { nil }

  static func stepHeight(_ step: WorkStep, style: Style) -> CGFloat {
    style.line(.small) + ((step.detail ?? "").isEmpty ? 0 : style.line(.small)) + style.space(10)
  }

  static func height(_ steps: [WorkStep], style: Style) -> CGFloat {
    steps.reduce(style.space(8)) { $0 + stepHeight($1, style: style) }
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    head.frame = CGRect(x: style.gutter + indent, y: 0, width: bounds.width - style.gutter * 2 - indent, height: headHeight)
    list.frame = CGRect(x: style.gutter + indent, y: headHeight, width: bounds.width - style.gutter * 2 - indent, height: max(bounds.height - headHeight, 0))
  }

  func setSteps(_ steps: [WorkStep], open: Bool) {
    guard open else {
      Motion.spring(style, 0.3) { self.list.alpha = 0 }
      return
    }
    if steps != shown {
      let known = shown.count
      shown = steps
      list.subviews.forEach { $0.removeFromSuperview() }
      let width = bounds.width - style.gutter * 2
      var y = style.space(8)
      let side = style.space(24)
      for (index, step) in steps.enumerated() {
        let height = WorkView.stepHeight(step, style: style)
        let row = UIView(frame: CGRect(x: 0, y: y, width: width, height: height))
        let sign = StepSign(step.state, style: style)
        sign.frame = CGRect(x: 0, y: 0, width: side - 8, height: style.line(.small))
        row.addSubview(sign)
        let label = UILabel(frame: CGRect(x: side, y: 0, width: width - side, height: style.line(.small)))
        label.text = step.label
        label.font = style.font(.small)
        label.textColor = step.state == .failed ? style.palette.broken : style.palette.text
        row.addSubview(label)
        if let detail = step.detail, !detail.isEmpty {
          let mono = UILabel(frame: CGRect(x: side, y: style.line(.small), width: width - side, height: style.line(.small)))
          mono.text = detail
          mono.font = style.font(.code).withSize(style.font(.small).pointSize * 0.94)
          mono.textColor = style.palette.muted
          mono.lineBreakMode = .byTruncatingMiddle
          row.addSubview(mono)
        }
        row.isAccessibilityElement = true
        row.accessibilityLabel = [step.label, step.detail].compactMap { $0 }.joined(separator: ", ")
        list.addSubview(row)
        if list.alpha > 0.5, known > 0, index >= known, window != nil {
          row.alpha = 0
          UIView.animate(withDuration: 0.25) { row.alpha = 1 }
        }
        y += height
      }
    }
    Motion.spring(style, 0.35) { self.list.alpha = 1 }
  }
}

/// How a step stands: a point that breathes, a hook, a cross.
@MainActor
private final class StepSign: UIView {
  private let image = UIImageView()
  private let point = UIView()
  private let running: Bool
  private let calm: Bool

  init(_ state: WorkStep.State, style: Style) {
    running = state == .running
    calm = style.reduceMotion
    super.init(frame: .zero)
    let size = style.font(.small).pointSize * 0.78
    let configuration = UIImage.SymbolConfiguration(pointSize: size, weight: .semibold)
    image.contentMode = .center
    if running {
      point.backgroundColor = style.palette.accent
      point.layer.cornerRadius = 3
      addSubview(point)
    } else {
      image.image = UIImage(systemName: state == .failed ? "xmark" : "checkmark", withConfiguration: configuration)
      image.tintColor = state == .failed ? style.palette.broken : style.palette.muted
      addSubview(image)
    }
  }

  required init?(coder: NSCoder) { nil }

  override func layoutSubviews() {
    super.layoutSubviews()
    image.frame = bounds
    point.frame = CGRect(x: bounds.midX - 3, y: bounds.midY - 3, width: 6, height: 6)
  }

  override func didMoveToWindow() {
    super.didMoveToWindow()
    guard window != nil, running, !calm else { return }
    let breath = CABasicAnimation(keyPath: "opacity")
    breath.fromValue = 1
    breath.toValue = 0.3
    breath.duration = 0.9
    breath.autoreverses = true
    breath.repeatCount = .infinity
    breath.timingFunction = CAMediaTimingFunction(name: .easeInEaseOut)
    point.layer.add(breath, forKey: "breath")
  }
}

/// The line itself. A new text rises into the place of the old one.
@MainActor
private final class WorkHead: PressControl {
  private let style: Style
  private var label = UILabel()
  private let time = UILabel()
  private let arrow = UIImageView()
  private let shine = CAGradientLayer()
  private var running = false

  init(style: Style) {
    self.style = style
    super.init(frame: .zero)
    pressScale = 0.99
    dress(label)
    time.font = style.digits(.body)
    time.textColor = style.palette.muted.withAlphaComponent(0.75)
    arrow.contentMode = .center
    arrow.tintColor = style.palette.muted
    arrow.image = UIImage(
      systemName: "chevron.right",
      withConfiguration: UIImage.SymbolConfiguration(pointSize: style.font(.small).pointSize * 0.8, weight: .semibold))
    addSubview(label)
    addSubview(time)
    addSubview(arrow)
  }

  required init?(coder: NSCoder) { nil }

  // A thin line, but a whole finger to hit it with.
  override func point(inside point: CGPoint, with event: UIEvent?) -> Bool {
    bounds.insetBy(dx: -8, dy: min((bounds.height - 44) / 2, 0)).contains(point)
  }

  private func dress(_ label: UILabel) {
    label.font = style.font(.body)
    label.textColor = style.palette.muted
    label.lineBreakMode = .byTruncatingTail
  }

  func show(_ text: String, time clock: String, running: Bool, open: Bool, animated: Bool = true) {
    accessibilityLabel = text
    accessibilityValue = clock
    if text != label.text {
      if animated, window != nil, label.text?.isEmpty == false {
        let old = label
        let fresh = UILabel()
        dress(fresh)
        fresh.text = text
        old.layer.mask = nil
        label = fresh
        addSubview(fresh)
        layoutSubviews()
        let shift: CGFloat = style.reduceMotion ? 0 : bounds.height * 0.45
        fresh.alpha = 0
        fresh.transform = CGAffineTransform(translationX: 0, y: shift)
        Motion.spring(style, 0.4, damping: 0.9) {
          fresh.alpha = 1
          fresh.transform = .identity
          old.alpha = 0
          old.transform = CGAffineTransform(translationX: 0, y: -shift)
        } done: { _ in old.removeFromSuperview() }
      } else {
        label.text = text
      }
    }
    self.running = running
    set(time: clock)
    let turn = open ? CGAffineTransform(rotationAngle: .pi / 2) : .identity
    if animated { Motion.spring(style, 0.35) { self.arrow.transform = turn } } else { arrow.transform = turn }
    setNeedsLayout()
    layoutIfNeeded()
    sheen()
  }

  func set(time clock: String) {
    guard time.text != clock else { return }
    time.text = clock
    accessibilityValue = clock
    setNeedsLayout()
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    let clock = ceil(time.intrinsicContentSize.width)
    let tail = (clock > 0 ? clock + 8 : 0) + 20
    let width = min(ceil(label.intrinsicContentSize.width), max(bounds.width - tail, 0))
    label.bounds = CGRect(x: 0, y: 0, width: width, height: bounds.height)
    label.center = CGPoint(x: width / 2, y: bounds.midY)
    time.frame = CGRect(x: width + 8, y: 0, width: clock, height: bounds.height)
    arrow.center = CGPoint(x: width + tail - 8, y: bounds.midY + 0.5)
    arrow.bounds = CGRect(x: 0, y: 0, width: 16, height: 16)
    if label.layer.mask === shine {
      CATransaction.begin()
      CATransaction.setDisableActions(true)
      shine.frame = label.bounds
      CATransaction.commit()
    }
  }

  /// While it runs a faint light passes over the words.
  private func sheen() {
    guard running, !style.reduceMotion, window != nil else {
      label.layer.mask = nil
      shine.removeAllAnimations()
      return
    }
    if label.layer.mask === shine, shine.animation(forKey: "pass") != nil { return }
    let full = UIColor.black.cgColor, faint = UIColor.black.withAlphaComponent(0.45).cgColor
    shine.colors = [full, faint, full]
    shine.startPoint = CGPoint(x: 0, y: 0.5)
    shine.endPoint = CGPoint(x: 1, y: 0.5)
    shine.locations = [-0.6, -0.3, 0]
    shine.frame = label.bounds
    label.layer.mask = shine
    let pass = CABasicAnimation(keyPath: "locations")
    pass.fromValue = [-0.6, -0.3, 0]
    pass.toValue = [1, 1.3, 1.6]
    pass.duration = 2.4
    pass.repeatCount = .infinity
    shine.add(pass, forKey: "pass")
  }

  override func didMoveToWindow() {
    super.didMoveToWindow()
    if window != nil { sheen() }
  }
}
