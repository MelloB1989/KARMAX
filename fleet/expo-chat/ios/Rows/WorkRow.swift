import UIKit

/// What the agent does. While it goes on this is one line that changes, beside
/// the figure, with the time it takes. Once over it folds to "Worked 2 min,
/// 6 steps"; a tap opens the steps.
@MainActor
final class WorkRow: Row {
  private var open = false
  private weak var made: WorkView?
  private var clock: Timer?

  private var parts: (steps: [WorkStep], since: Double, seconds: Double?) {
    guard case .work(let steps, let since, let seconds) = item.content else { return ([], 0, 0) }
    return (steps, since, seconds)
  }

  /// Still going on.
  var runs: Bool { parts.seconds == nil }
  var headMiddle: CGFloat { headHeight / 2 }
  private var headHeight: CGFloat { runs ? max(style.line(.body), 28) : style.line(.small) + 4 }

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
    let current = steps.last { $0.state == .running }?.label ?? thinks ?? steps.last?.label
    return (current ?? "", now >= 2 ? WorkRow.time(now, words: words) : "")
  }

  override var plain: String {
    ([headline.text] + parts.steps.map { [$0.label, $0.detail].compactMap { $0 }.joined(separator: "  ") }).joined(separator: "\n")
  }

  /// Said between two steps, while no tool runs: "Thinks".
  private var thinks: String?

  func think(_ label: String?) {
    guard label != thinks else { return }
    thinks = label
    guard runs else { return }
    let line = headline
    made?.head.show(line.text, time: line.time, over: false, open: open)
  }

  override func changed(from old: Item) {
    let line = headline
    var before = "", ran = false
    if case .work(let steps, _, let seconds) = old.content {
      ran = seconds == nil
      before = (steps.last { $0.state == .running } ?? steps.last)?.label ?? ""
    }
    let ends = ran && !runs
    if ends {
      // The way in from the right is the movement of the words, not of the row.
      setIndent(0, animated: false)
    } else if runs, before != line.text {
      host.stepCame()
    }
    made?.head.show(line.text, time: line.time, over: !runs, open: open, folds: ends)
    if open { made?.setSteps(parts.steps, open: true) }
    count()
    resize(animated: true)
  }

  override func layout(_ width: CGFloat) -> CGFloat {
    headHeight + (open ? WorkView.height(parts.steps, style: style) : 0)
  }

  override func estimate(_ width: CGFloat) -> CGFloat { headHeight }

  override func makeView() -> UIView {
    let view = WorkView(frame: CGRect(x: 0, y: 0, width: width, height: height ?? 0), style: style)
    let line = headline
    view.head.show(line.text, time: line.time, over: !runs, open: open, animated: false)
    view.head.accessibilityHint = Reader.string(words[open ? "hideSteps" : "showSteps"])
    view.headHeight = { [weak self] in self?.headHeight ?? 24 }
    view.setIndent(indent, animated: false)
    view.setSteps(parts.steps, open: open)
    view.head.onTap = { [weak self] in self?.toggle() }
    made = view
    count()
    return view
  }

  override func willDrop() {
    clock?.invalidate()
    clock = nil
  }

  private func toggle() {
    guard !runs, !parts.steps.isEmpty else { return }
    open.toggle()
    let line = headline
    made?.setSteps(parts.steps, open: open)
    made?.head.show(line.text, time: line.time, over: true, open: open)
    made?.head.accessibilityHint = Reader.string(words[open ? "hideSteps" : "showSteps"])
    resize(animated: true)
  }

  private func count() {
    clock?.invalidate()
    clock = nil
    guard runs, made != nil else { return }
    let timer = Timer(timeInterval: 0.5, repeats: true) { [weak self] timer in
      MainActor.assumeIsolated {
        guard let self, self.runs else { return timer.invalidate() }
        self.made?.head.set(time: self.headline.time)
      }
    }
    RunLoop.main.add(timer, forMode: .common)
    clock = timer
  }

  /// The figure stands at the beginning of this line while it is the last one
  /// and still going on; the words make room for it.
  private(set) var indent: CGFloat = 0

  func setIndent(_ new: CGFloat, animated: Bool = true) {
    guard new != indent else { return }
    indent = new
    made?.setIndent(new, animated: animated)
  }
}

@MainActor
private final class WorkView: UIView {
  let head: WorkHead
  var headHeight: () -> CGFloat = { 24 }
  private let list = UIView()
  private let style: Style
  private var shown: [WorkStep] = []

  private var indent: CGFloat = 0

  func setIndent(_ new: CGFloat, animated: Bool) {
    indent = new
    setNeedsLayout()
    if animated, window != nil { Motion.move(style, 0.4) { self.layoutIfNeeded() } }
  }

  init(frame: CGRect, style: Style) {
    self.style = style
    head = WorkHead(style: style)
    super.init(frame: frame)
    list.clipsToBounds = true
    list.alpha = 0
    addSubview(list)
    addSubview(head)
  }

  required init?(coder: NSCoder) { nil }

  private static func stepHeight(_ step: WorkStep, style: Style) -> CGFloat {
    style.line(.tight) + ((step.detail ?? "").isEmpty ? 0 : style.line(.small) + 2)
  }

  static func height(_ steps: [WorkStep], style: Style) -> CGFloat {
    steps.reduce(4) { $0 + stepHeight($1, style: style) + style.space(12) }
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    let height = headHeight()
    head.frame = CGRect(x: style.gutter + indent, y: 0, width: bounds.width - style.gutter * 2 - indent, height: height)
    list.frame = CGRect(x: style.gutter, y: height, width: bounds.width - style.gutter * 2, height: max(bounds.height - height, 0))
  }

  func setSteps(_ steps: [WorkStep], open: Bool) {
    if open, steps != shown {
      shown = steps
      list.subviews.forEach { $0.removeFromSuperview() }
      let width = bounds.width - style.gutter * 2
      let side = style.space(16) + 10
      var y = style.space(12)
      for step in steps {
        let height = WorkView.stepHeight(step, style: style), line = style.line(.tight)
        let row = UIView(frame: CGRect(x: 0, y: y, width: width, height: height))
        let sign = UIImageView(frame: CGRect(x: 0, y: 0, width: style.space(16), height: line))
        sign.contentMode = .center
        sign.tintColor = step.state == .failed ? style.palette.broken : style.palette.muted
        sign.image = UIImage(
          systemName: step.state == .failed ? "xmark" : "checkmark",
          withConfiguration: UIImage.SymbolConfiguration(pointSize: style.font(.small).pointSize * 0.85, weight: .medium))
        row.addSubview(sign)
        let label = UILabel(frame: CGRect(x: side, y: 0, width: width - side, height: line))
        label.text = step.label
        label.font = style.font(.body)
        label.textColor = style.palette.text
        row.addSubview(label)
        if let detail = step.detail, !detail.isEmpty {
          let mono = UILabel(frame: CGRect(x: side, y: line + 2, width: width - side, height: style.line(.small)))
          mono.text = detail
          mono.font = style.font(.code).withSize(style.font(.small).pointSize)
          mono.textColor = style.palette.muted
          row.addSubview(mono)
        }
        row.isAccessibilityElement = true
        row.accessibilityLabel = [step.label, step.detail].compactMap { $0 }.joined(separator: ", ")
        list.addSubview(row)
        y += height + style.space(12)
      }
    }
    if window == nil { list.alpha = open ? 1 : 0 } else { Motion.spring(style, open ? 0.35 : 0.25) { self.list.alpha = open ? 1 : 0 } }
  }
}

/// The line itself. A new text rises into the place of the old one.
@MainActor
private final class WorkHead: PressControl {
  private let style: Style
  private var label = UILabel()
  private let time = UILabel()
  private let arrow = UIImageView()
  private var over = false

  init(style: Style) {
    self.style = style
    super.init(frame: .zero)
    pressScale = 1
    label.textColor = style.palette.muted
    time.font = style.digits(.small)
    time.textColor = style.palette.live
    arrow.contentMode = .center
    arrow.tintColor = style.palette.muted
    arrow.image = UIImage(
      systemName: "chevron.right",
      withConfiguration: UIImage.SymbolConfiguration(pointSize: style.font(.small).pointSize * 0.75, weight: .semibold))
    addSubview(label)
    addSubview(time)
    addSubview(arrow)
  }

  required init?(coder: NSCoder) { nil }

  // A thin line, but a whole finger to hit it with.
  override func point(inside point: CGPoint, with event: UIEvent?) -> Bool {
    over && bounds.insetBy(dx: -8, dy: min((bounds.height - 44) / 2, 0)).contains(point)
  }

  func show(_ text: String, time clock: String, over: Bool, open: Bool, animated: Bool = true, folds: Bool = false) {
    accessibilityLabel = text
    accessibilityValue = clock
    accessibilityTraits = over ? .button : [.staticText, .updatesFrequently]
    self.over = over
    let old = label, clockAt = time.center
    if text != old.text {
      label = UILabel()
      label.textColor = style.palette.muted
      label.text = text
      label.font = over ? style.digits(.small) : style.font(.body)
      addSubview(label)
    }
    time.text = clock
    layoutSubviews()
    if label !== old {
      if animated, window != nil, old.text?.isEmpty == false {
        if !clock.isEmpty, abs(time.center.x - clockAt.x) > 1 {
          // It stands after the new words now, where the old ones still are.
          time.alpha = 0
          UIView.animate(withDuration: 0.2, delay: 0.16, options: [.curveEaseOut]) { self.time.alpha = 1 }
        }
        if folds {
          // Two lines of about the same height: the old one is quickly gone.
          UIView.animate(withDuration: 0.12, delay: 0, options: [.curveEaseOut]) { old.alpha = 0 } completion: { _ in old.removeFromSuperview() }
          let fresh = label
          fresh.alpha = 0
          if !style.reduceMotion { fresh.transform = CGAffineTransform(translationX: 40, y: 12) }
          Motion.spring(style, 0.42) {
            fresh.alpha = 1
            fresh.transform = .identity
          }
        } else {
          Roll.out(old, height: bounds.height, style) { old.removeFromSuperview() }
          Roll.in(label, height: bounds.height, style)
        }
      } else {
        old.removeFromSuperview()
      }
    }
    let change = {
      self.arrow.alpha = over ? 1 : 0
      self.arrow.transform = open ? CGAffineTransform(rotationAngle: .pi / 2) : .identity
    }
    if animated { Motion.spring(style, 0.3, change) } else { change() }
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
    let tail: CGFloat = over ? 18 : clock > 0 ? clock + 10 : 0
    let width = min(ceil(label.intrinsicContentSize.width), max(bounds.width - tail, 0))
    label.bounds = CGRect(x: 0, y: 0, width: width, height: bounds.height)
    label.center = CGPoint(x: width / 2, y: bounds.midY)
    // Both stand on one line, though one is smaller.
    let drop = over ? 0 : (style.font(.body).capHeight - style.font(.small).capHeight) / 2
    time.frame = CGRect(x: width + 10, y: drop, width: clock, height: bounds.height)
    arrow.bounds = CGRect(x: 0, y: 0, width: 14, height: 14)
    arrow.center = CGPoint(x: width + 6 + 6, y: bounds.midY + 0.5)
  }
}
