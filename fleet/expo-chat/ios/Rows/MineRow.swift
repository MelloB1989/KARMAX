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

  private var noteText: (String, UIColor)? {
    switch parts.state {
    case .sent: return nil
    case .sending: return slow ? (Reader.string(words["sending"]), style.palette.muted) : nil
    case .waiting: return (Reader.string(words["waiting"]), style.palette.muted)
    case .failed: return (Reader.string(words["failed"]) + "  " + Reader.string(words["retry"]), style.palette.broken)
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
    Motion.spring(style) { self.bubbleView?.quiet = self.parts.state == .waiting }
  }

  private var spoken: String {
    [parts.author ?? Reader.string(words["you"]), parts.text, noteText?.0].compactMap { $0 }.joined(separator: ", ")
  }

  override func reset() { box = nil; author = nil }

  static func pad(_ style: Style) -> CGSize { CGSize(width: 16, height: style.space(9)) }

  override func layout(_ width: CGFloat) -> CGFloat {
    let pad = MineRow.pad(style)
    let most = ((width - gutter * 2) * 0.8).rounded()
    let box = TextBox(Typeset.plain(parts.text, .body, colour: style.palette.onMine, style: style), width: most - pad.width * 2)
    self.box = box
    var y: CGFloat = 0
    if let name = parts.author {
      author = TextBox(Typeset.plain(name, .small, colour: style.palette.muted, style: style), width: most, lines: 1)
      y = author!.size.height + 4
    }
    let size = CGSize(width: max(box.size.width + pad.width * 2, style.space(44)), height: box.size.height + pad.height * 2)
    bubble = CGRect(x: width - gutter - size.width, y: y, width: size.width, height: size.height)
    y = bubble.maxY
    if noteText != nil { y += 4 + style.line(.small) }
    return y
  }

  override func estimate(_ width: CGFloat) -> CGFloat {
    let perLine = max(width * 0.7 / (style.font(.body).pointSize * 0.5), 8)
    return (CGFloat(parts.text.count) / perLine).rounded(.up) * style.line(.body) + style.space(18)
  }

  /// The bubble within the row.
  var bubbleFrame: CGRect { bubble }

  func makeBubble() -> BubbleView {
    let pad = MineRow.pad(style)
    let text = TextBox(Typeset.plain(parts.text, .body, colour: style.palette.onMine, style: style), width: bubble.width - pad.width * 2 + 1)
    return BubbleView(text, style: style, size: bubble.size)
  }

  override func makeView() -> UIView {
    let made = UIView(frame: CGRect(x: 0, y: 0, width: width, height: height ?? 0))
    if let author { author.put(in: made, x: width - gutter - 6 - author.size.width, y: 0) }
    let bubbleView = BubbleView(box!, style: style, size: bubble.size)
    bubbleView.frame = bubble
    bubbleView.quiet = parts.state == .waiting
    bubbleView.isAccessibilityElement = true
    bubbleView.accessibilityLabel = spoken
    bubbleView.accessibilityTraits = .staticText
    made.addSubview(bubbleView)
    addMenu(to: bubbleView)
    self.bubbleView = bubbleView
    let label = UILabel()
    label.textAlignment = .right
    label.font = style.font(.small)
    made.addSubview(label)
    note = label
    made.addGestureRecognizer(UITapGestureRecognizer(target: self, action: #selector(tapped)))
    placeNote()
    return made
  }

  private func placeNote() {
    guard let note else { return }
    note.frame = CGRect(x: gutter, y: bubble.maxY + 4, width: width - gutter * 2 - 6, height: style.line(.small))
    note.text = noteText?.0
    note.textColor = noteText?.1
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

@MainActor
final class BubbleView: UIView {
  let ground = UIView()
  private let box: TextBox
  let text: TextCanvas

  init(_ box: TextBox, style: Style, size: CGSize) {
    self.box = box
    let pad = MineRow.pad(style)
    text = box.put(in: ground, x: ((size.width - box.size.width) / 2).rounded(), y: pad.height)
    super.init(frame: CGRect(origin: .zero, size: size))
    ground.frame = bounds
    ground.autoresizingMask = [.flexibleWidth, .flexibleHeight]
    ground.backgroundColor = style.palette.mine
    ground.layer.cornerRadius = min(style.radius.bubble, size.height / 2)
    ground.layer.cornerCurve = .continuous
    insertSubview(ground, at: 0)
    // The text stands on the bubble, not in it: in flight the two move apart.
    text.frame.origin = CGPoint(x: text.frame.minX, y: pad.height)
    addSubview(text)
  }

  required init?(coder: NSCoder) { nil }

  var quiet = false { didSet { ground.alpha = quiet ? 0.6 : 1 } }
}
