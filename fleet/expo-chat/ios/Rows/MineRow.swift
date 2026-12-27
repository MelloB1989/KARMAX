import UIKit

/// The person's own words: a compact bubble on the right.
@MainActor
final class MineRow: Row {
  private var box: TextBox?
  private var author: TextBox?
  private var bubble = CGRect.zero
  private weak var bubbleView: BubbleView?
  private weak var note: UILabel?
  /// "Sending" is only said when it takes long enough to be worth a word.
  private var slow = false
  private var timer: DispatchWorkItem?

  private var parts: (text: String, author: String?, state: Item.SendState) {
    guard case .mine(let text, let author, let state) = item.content else { return ("", nil, .sent) }
    return (text, author, state)
  }

  override init(_ item: Item, host: RowHost) {
    super.init(item, host: host)
    watch()
  }

  private func watch() {
    timer?.cancel()
    guard parts.state == .sending else { slow = false; return }
    let work = DispatchWorkItem { [weak self] in
      guard let self, self.parts.state == .sending else { return }
      self.slow = true
      self.resize(animated: true)
      self.showNote()
    }
    timer = work
    DispatchQueue.main.asyncAfter(deadline: .now() + 1.2, execute: work)
  }

  override var plain: String { parts.text }
  override var lifted: UIView? { bubbleView }
  override var liftedRadius: CGFloat { style.radius.bubble }

  private var noteText: (String, NSAttributedString)? {
    func quiet(_ key: String) -> (String, NSAttributedString) {
      let word = Reader.string(words[key])
      return (word, NSAttributedString(string: word, attributes: [.font: style.font(.small), .foregroundColor: style.palette.muted]))
    }
    switch parts.state {
    case .sent: return nil
    case .sending: return slow ? quiet("sending") : nil
    case .waiting: return quiet("waiting")
    case .failed: 
      let (failed, line) = quiet("failed")
      let all = NSMutableAttributedString(string: "●  ", attributes: [
        .font: style.font(.small).withSize(style.font(.small).pointSize * 0.62), .foregroundColor: style.palette.broken,
        .baselineOffset: 1.5,
      ])
      all.append(line)
      let retry = Reader.string(words["retry"])
      all.append(NSAttributedString(string: "   " + retry, attributes: [
        .font: style.font(.medium).withSize(style.font(.small).pointSize), .foregroundColor: style.palette.text,
      ]))
      return (failed + ", " + retry, all)
    }
  }

  override func changed(from old: Item) {
    watch()
    guard case .mine(let text, let author, _) = old.content else { return }
    if text != parts.text || author != parts.author {
      restyle()
      resize(animated: false)
      return
    }
    resize(animated: true)
    showNote()
    bubbleView?.accessibilityLabel = spoken
  }

  private var spoken: String {
    [parts.author ?? Reader.string(words["you"]), parts.text, noteText?.0].compactMap { $0 }.joined(separator: ", ")
  }

  override func reset() { box = nil; author = nil }

  static func pad(_ style: Style) -> CGSize { CGSize(width: 16, height: style.space(10)) }

  override func layout(_ width: CGFloat) -> CGFloat {
    let pad = MineRow.pad(style)
    let most = ((width - gutter * 2) * 0.82).rounded()
    let box = TextBox(Typeset.plain(parts.text, .tight, colour: style.palette.onMine, style: style), width: most - pad.width * 2)
    self.box = box
    var y: CGFloat = 0
    if let name = parts.author {
      author = TextBox(Typeset.plain(name, .small, colour: style.palette.muted, style: style), width: most, lines: 1)
      y = author!.size.height + 4
    }
    let size = CGSize(width: max(box.size.width + pad.width * 2, style.space(44)), height: box.size.height + pad.height * 2)
    bubble = CGRect(x: width - gutter - size.width, y: y, width: size.width, height: size.height)
    y = bubble.maxY
    if noteText != nil { y += 6 + style.line(.small) }
    return y
  }

  override func estimate(_ width: CGFloat) -> CGFloat {
    let perLine = max(width * 0.7 / (style.font(.body).pointSize * 0.5), 8)
    return (CGFloat(parts.text.count) / perLine).rounded(.up) * style.line(.body) + style.space(18)
  }

  /// The bubble within the row.
  var bubbleFrame: CGRect { bubble }

  func shine() { bubbleView?.shine(style) }

  /// A second one, for the flight: its words begin in the colour of the field.
  func makeBubble() -> (view: BubbleView, before: TextCanvas) {
    let pad = MineRow.pad(style)
    func box(_ colour: UIColor) -> TextBox {
      TextBox(Typeset.plain(parts.text, .tight, colour: colour, style: style), width: bubble.width - pad.width * 2 + 1)
    }
    let view = BubbleView(box(style.palette.onMine), style: style, size: bubble.size)
    let before = box(style.palette.text).put(in: view, x: view.text.frame.minX, y: view.text.frame.minY)
    return (view, before)
  }

  override func makeView() -> UIView {
    let made = UIView(frame: CGRect(x: 0, y: 0, width: width, height: height ?? 0))
    if let author { author.put(in: made, x: width - gutter - 6 - author.size.width, y: 0) }
    let bubbleView = BubbleView(box!, style: style, size: bubble.size)
    bubbleView.frame = bubble
    bubbleView.isAccessibilityElement = true
    bubbleView.accessibilityLabel = spoken
    bubbleView.accessibilityTraits = .staticText
    made.addSubview(bubbleView)
    addMenu(to: bubbleView)
    self.bubbleView = bubbleView
    let label = UILabel()
    label.textAlignment = .right
    made.addSubview(label)
    note = label
    made.addGestureRecognizer(UITapGestureRecognizer(target: self, action: #selector(tapped)))
    placeNote()
    return made
  }

  private func placeNote() {
    guard let note else { return }
    note.frame = CGRect(x: gutter, y: bubble.maxY + 6, width: width - gutter * 2 - 6, height: style.line(.small))
    note.attributedText = noteText?.1
    note.alpha = noteText == nil ? 0 : 1
  }

  private func showNote() {
    guard let note else { return }
    UIView.transition(with: note, duration: 0.2, options: [.transitionCrossDissolve, .allowUserInteraction]) { self.placeNote() }
  }

  @objc private func tapped() {
    if parts.state == .failed { host.send("onRetry", ["id": item.id]) }
  }
}

/// A ground of one colour or of two, with the light from the upper left.
@MainActor
final class Ground: UIView {
  override class var layerClass: AnyClass { CAGradientLayer.self }

  func fill(_ colours: [UIColor]) {
    guard let gradient = layer as? CAGradientLayer, let first = colours.first else { return }
    gradient.colors = [first.cgColor, (colours.count > 1 ? colours[1] : first).cgColor]
    gradient.startPoint = CGPoint(x: 0, y: 0)
    gradient.endPoint = CGPoint(x: 1, y: 1)
  }
}

@MainActor
final class BubbleView: UIView {
  /// It was sent: a light from the upper left comes and goes, once.
  func shine(_ style: Style) {
    guard !style.reduceMotion, style.aurora.count >= 3 else { return }
    let t = style.aurora[2]
    let colour = UIColor(red: CGFloat(t.r), green: CGFloat(t.g), blue: CGFloat(t.b), alpha: 1)
    let light = CAGradientLayer()
    light.type = .radial
    light.frame = ground.bounds
    light.startPoint = .zero
    light.endPoint = CGPoint(x: 0.9, y: 1.2)
    light.colors = [colour.withAlphaComponent(0.55).cgColor, colour.withAlphaComponent(0).cgColor]
    light.opacity = 0
    ground.layer.addSublayer(light)
    let pass = CAKeyframeAnimation(keyPath: "opacity")
    pass.values = [0, 1, 0]
    pass.keyTimes = [0, 0.35, 1]
    pass.duration = 0.48
    pass.beginTime = CACurrentMediaTime() + 0.23
    light.add(pass, forKey: "pass")
    DispatchQueue.main.asyncAfter(deadline: .now() + 0.8) { light.removeFromSuperlayer() }
  }

  let ground = Ground()
  private let box: TextBox
  let text: TextCanvas

  init(_ box: TextBox, style: Style, size: CGSize) {
    self.box = box
    let pad = MineRow.pad(style)
    text = box.put(in: ground, x: ((size.width - box.size.width) / 2).rounded(), y: pad.height)
    super.init(frame: CGRect(origin: .zero, size: size))
    ground.frame = bounds
    ground.autoresizingMask = [.flexibleWidth, .flexibleHeight]
    ground.fill(style.palette.mine)
    ground.layer.cornerRadius = min(style.radius.bubble, size.height / 2)
    ground.layer.cornerCurve = .continuous
    ground.clipsToBounds = true
    insertSubview(ground, at: 0)
    // The text stands on the bubble, not in it: in flight the two move apart.
    text.frame.origin = CGPoint(x: text.frame.minX, y: pad.height)
    addSubview(text)
  }

  required init?(coder: NSCoder) { nil }
}
