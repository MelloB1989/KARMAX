import UIKit

/// Something to look at and decide: what it says now, what it would say.
@MainActor
final class CardRow: BoxRow {
  private struct Line {
    var box: TextBox
    var at: CGPoint
    /// The ground behind it, for what a change adds.
    var ground: CGRect?
    /// Drawn through: it is no longer to be so.
    var struck = false
  }

  private var lines: [Line] = []
  private var links: [(part: CardPart, frame: CGRect)] = []
  private var buttonsAt: CGPoint?
  private var signAt: CGRect?
  private var tapped: String?
  /// It has just been done: where the button was that did it.
  private var doneFrom: CGRect?
  private var mainButton: CGRect?
  private weak var note: UIView?
  private weak var mark: DoneMark?
  /// Only the state is another; what the card says is the same.
  private var same = false
  private var strikes: [(plain: UIView, struck: UIView)] = []
  private var covers: [UIView] = []
  static let circle: CGFloat = 28

  private var parts: (change: Bool, title: String, detail: String?, parts: [CardPart], actions: [CardAction], state: Item.CardState?, note: String?) {
    guard case .card(let change, let title, let detail, let parts, let actions, let state, let note) = item.content else {
      return (false, "", nil, [], [], nil, nil)
    }
    return (change, title, detail, parts, actions, state, note)
  }

  private var pad: CGFloat { 20 }

  override var plain: String {
    let p = parts
    let body = p.parts.map { part -> String in
      part.facts.isEmpty
        ? [part.label, part.text].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: ": ")
        : part.facts.map { $0.joined(separator: ": ") }.joined(separator: "\n")
    }
    return ([p.title, p.detail ?? ""] + body + [p.note ?? ""]).filter { !$0.isEmpty }.joined(separator: "\n")
  }

  override func changed(from old: Item) {
    var ends = false
    if case .card(_, _, _, _, _, let before, _) = old.content { ends = before != .done && parts.state == .done }
    if ends { doneFrom = mainButton }
    same = false
    if case .card(_, let title, let detail, let body, _, _, _) = old.content {
      same = title == parts.title && detail == parts.detail && body == parts.parts
    }
    if parts.state != .busy { tapped = nil }
    refresh(animated: true)
    doneFrom = nil
  }

  override func arrive() {
    rise()
    guard !style.reduceMotion else { return }
    for (plain, struck) in strikes {
      plain.isHidden = false
      struck.uncover(style, after: 0.36, 0.4) { [weak plain] in plain?.isHidden = true }
    }
    for cover in covers { cover.uncover(style, after: 0.72, 0.44) }
  }

  override func dress(_ ground: UIView) {
    ground.backgroundColor = style.palette.raised
    ground.layer.cornerRadius = style.radius.card
    ground.layer.cornerCurve = .continuous
    ground.clipsToBounds = true
  }

  /// From where to where its buttons stand within the row.
  var buttonsSpan: ClosedRange<CGFloat>? {
    guard let top = buttonsAt?.y, let end = height, end - pad > top else { return nil }
    return top...(end - pad)
  }

  private var showsActions: Bool { !parts.actions.isEmpty && parts.state != .done }

  private func buttons() -> [WordButton] {
    parts.actions.map { action in
      let button = WordButton(action.label, main: action.main, style: style)
      let busy = parts.state == .busy || tapped != nil
      button.busy = busy && (tapped == action.id || (tapped == nil && action.main))
      button.isEnabled = !busy || button.busy
      button.onTap = { [weak self, weak button] in
        self?.tap(action)
        button?.busy = true
      }
      return button
    }
  }

  override func layout(_ width: CGFloat) -> CGFloat {
    let p = parts
    let inner = width - gutter * 2 - pad * 2
    lines = []
    links = []
    signAt = nil
    buttonsAt = nil
    var y = pad
    func add(_ text: NSAttributedString, x: CGFloat = 0, gap: CGFloat = 0, width: CGFloat? = nil) {
      let box = TextBox(text, width: width ?? inner - x)
      y += gap
      lines.append(Line(box: box, at: CGPoint(x: pad + x, y: y)))
      y += box.size.height
    }
    func text(_ words: String, _ role: Style.Role, _ colour: UIColor) -> NSAttributedString {
      Typeset.plain(words, role, colour: colour, style: style)
    }
    add(text(p.title, .title3, style.palette.text))
    if let detail = p.detail, !detail.isEmpty { add(text(detail, .small, style.palette.muted), gap: 2) }
    var last: CardPart.Kind?
    for part in p.parts {
      y += style.space(part.kind == .after && last == .before ? 10 : 16)
      last = part.kind
      switch part.kind {
      case .text: add(text(part.text, .body, style.palette.text))
      case .before:
        if let label = part.label { add(text(label, .small, style.palette.muted)) }
        add(text(part.text, .tight, style.palette.muted))
        lines[lines.count - 1].struck = true
      case .after:
        let label = part.label.map { TextBox(text($0, .small, style.palette.onAdded.withAlphaComponent(0.8)), width: inner - 20) }
        let box = TextBox(text(part.text, .tight, style.palette.onAdded), width: inner - 20)
        let above = label?.size.height ?? 0, side = style.space(12)
        // The ground reaches a little out of the text's edge.
        let ground = CGRect(x: pad - 4, y: y, width: inner + 8, height: above + box.size.height + side * 2)
        lines.append(Line(box: box, at: CGPoint(x: pad + 10, y: y + side + above), ground: ground))
        if let label { lines.append(Line(box: label, at: CGPoint(x: pad + 10, y: y + side), ground: ground)) }
        y += ground.height
      case .facts:
        let labels = part.facts.map { TextBox(text($0[0], .body, style.palette.muted), width: inner * 0.42) }
        let left = (labels.map(\.size.width).max() ?? 0) + 20
        for (index, fact) in part.facts.enumerated() {
          let value = NSMutableAttributedString(attributedString: text(fact[1], .body, style.palette.text))
          value.addAttribute(.font, value: style.digits(.body), range: NSRange(location: 0, length: value.length))
          let box = TextBox(value, width: inner - left)
          let height = max(labels[index].size.height, box.size.height)
          lines.append(Line(box: labels[index], at: CGPoint(x: pad, y: y)))
          lines.append(Line(box: box, at: CGPoint(x: pad + left, y: y)))
          y += height + (index < part.facts.count - 1 ? 6 : 0)
        }
      case .link:
        let height = LinkView.height(part, width: inner, style: style)
        links.append((part, CGRect(x: pad, y: y, width: inner, height: height)))
        y += height
      }
    }
    let words = p.note ?? ""
    if p.state == .done, !(words.isEmpty && p.actions.isEmpty) {
      // One line in the place of the buttons: the circle and the note.
      y += style.space(16)
      let room = CardRow.circle + 12
      let box = TextBox(text(words, .body, style.palette.text), width: inner - room)
      let height = max(box.size.height, 44)
      signAt = CGRect(x: pad - 4, y: y + (height - CardRow.circle) / 2, width: CardRow.circle, height: CardRow.circle)
      if !words.isEmpty { lines.append(Line(box: box, at: CGPoint(x: pad - 4 + room, y: y + ((height - box.size.height) / 2).rounded()))) }
      return y + height + pad - 4
    }
    if !words.isEmpty {
      y += style.space(16)
      let side = p.state == .failed ? style.space(20) : 0
      if side > 0 { signAt = CGRect(x: pad, y: y + (style.line(.body) - 8) / 2, width: 8, height: 8) }
      add(text(words, .body, style.palette.muted), x: side)
    }
    if showsActions {
      y += style.space(16)
      buttonsAt = CGPoint(x: pad - 4, y: y)
      return y + WordButton.arrange(buttons(), width: inner + 8, place: false) + pad - 4
    }
    return y + pad
  }

  override func estimate(_ width: CGFloat) -> CGFloat { style.space(120) + CGFloat(parts.parts.count) * style.space(60) }

  override func build(on content: UIView) {
    strikes = []
    covers = []
    note = nil
    for line in lines {
      var host = content, at = line.at
      if let frame = line.ground {
        // What a change adds stands in one box, to be uncovered as one.
        if let box = covers.last, box.frame == frame {
          host = box
        } else {
          let box = UIView(frame: frame)
          box.backgroundColor = style.palette.added
          box.layer.cornerRadius = max(style.radius.card - 10, 0)
          box.layer.cornerCurve = .continuous
          content.addSubview(box)
          covers.append(box)
          host = box
        }
        at = CGPoint(x: at.x - frame.minX, y: at.y - frame.minY)
      }
      let canvas = line.box.put(in: host, x: at.x, y: at.y)
      canvas.isAccessibilityElement = true
      canvas.accessibilityLabel = line.box.layout.text.string
      if line.struck {
        let words = NSMutableAttributedString(attributedString: line.box.layout.text)
        words.addAttributes(
          [.strikethroughStyle: NSUnderlineStyle.single.rawValue, .strikethroughColor: style.palette.muted],
          range: NSRange(location: 0, length: words.length))
        let struck = TextBox(words, width: width - gutter * 2 - pad * 2).put(in: host, x: at.x, y: at.y)
        struck.isAccessibilityElement = true
        struck.accessibilityLabel = canvas.accessibilityLabel
        canvas.isAccessibilityElement = false
        canvas.isHidden = true
        strikes.append((canvas, struck))
      }
      note = canvas
    }
    for link in links {
      let view = LinkView(link.part, style: style, frame: link.frame)
      view.onTap = { [weak self] in if let url = link.part.url { self?.host.send("onLink", ["url": url]) } }
      content.addSubview(view)
    }
    if let signAt, parts.state == .done {
      let made = DoneMark(style: style, frame: signAt)
      content.addSubview(made)
      mark = made
    } else if let signAt {
      let point = UIView(frame: signAt)
      point.layer.cornerRadius = signAt.width / 2
      point.backgroundColor = style.palette.broken
      content.addSubview(point)
    }
    mainButton = nil
    if let buttonsAt {
      let made = buttons()
      _ = WordButton.arrange(made, width: width - gutter * 2 - pad * 2 + 8, place: true, at: buttonsAt)
      made.forEach { content.addSubview($0) }
      mainButton = made.first { $0.main }?.frame
    }
    if content.interactions.isEmpty { addMenu(to: content) }
  }

  override var swaps: Bool { same }

  override func swapped(from old: UIView?) {
    if let content, let old {
      // The quiet buttons go; the main one becomes the mark.
      let left = old.subviews.compactMap { $0 as? WordButton }.filter { !showsActions && (!$0.main || doneFrom == nil) }
      for button in left {
        button.leaves = true
        button.isUserInteractionEnabled = false
        content.addSubview(button)
        UIView.animate(withDuration: 0.18, delay: 0, options: [.curveEaseOut]) { button.alpha = 0 } completion: { _ in button.removeFromSuperview() }
      }
    }
    var delay = 0.0
    if let from = doneFrom, let signAt, let mark {
      mark.shrink(from: CGRect(x: from.minX, y: signAt.midY - from.height / 2, width: from.width, height: from.height))
      delay = style.reduceMotion ? 0 : 0.74
    }
    if !(parts.note ?? "").isEmpty, let words = note {
      words.alpha = 0
      UIView.animate(withDuration: 0.3, delay: delay, options: [.curveEaseOut, .allowUserInteraction]) { words.alpha = 1 }
    }
  }

  override var lifted: UIView? { ground }

  private func tap(_ action: CardAction) {
    guard tapped == nil, parts.state != .busy else { return }
    if action.main { Haptic.approve() }
    host.send("onAction", ["item": item.id, "action": action.id])
  }
}

/// The button that did it becomes a circle with a tick, green for a moment.
@MainActor
private final class DoneMark: UIView {
  private let ground = UIView()
  private let tick: Tick
  private let style: Style

  init(style: Style, frame: CGRect) {
    self.style = style
    tick = Tick(side: 14, colour: style.palette.onAdded)
    super.init(frame: frame)
    isUserInteractionEnabled = false
    ground.frame = bounds
    ground.layer.cornerRadius = frame.height / 2
    ground.backgroundColor = style.palette.added
    tick.center = CGPoint(x: bounds.midX, y: bounds.midY)
    addSubview(ground)
    addSubview(tick)
  }

  required init?(coder: NSCoder) { nil }

  /// `from` in the coordinates of the parent.
  func shrink(from: CGRect) {
    ground.backgroundColor = style.palette.done
    tick.turn(style.palette.background, after: 0, 0.01)
    tick.draw(after: 0.1)
    let small = ground.frame, middle = tick.center
    if !style.reduceMotion {
      let big = from.offsetBy(dx: -frame.minX, dy: -frame.minY)
      ground.frame = big
      ground.layer.cornerRadius = min(big.height / 2, 22)
      tick.center = CGPoint(x: big.midX, y: big.midY)
      Motion.spring(style, 0.42, delay: 0.52) {
        self.ground.frame = small
        self.ground.layer.cornerRadius = small.height / 2
        self.tick.center = middle
      }
    }
    UIView.animate(withDuration: 0.6, delay: 1.1, options: [.curveEaseInOut]) { self.ground.backgroundColor = self.style.palette.added }
    DispatchQueue.main.asyncAfter(deadline: .now() + 1.1) { [weak self] in
      guard let self else { return }
      self.tick.turn(self.style.palette.onAdded, after: 0, 0.6)
    }
  }
}

/// A link within a card: its title and one line about it.
@MainActor
private final class LinkView: PressControl {
  private static func texts(_ part: CardPart, width: CGFloat, style: Style) -> (TextBox, TextBox?) {
    (
      TextBox(Typeset.plain(part.label ?? part.url ?? "", .tightMedium, style: style), width: width),
      part.text.isEmpty ? nil : TextBox(Typeset.plain(part.text, .small, colour: style.palette.muted, style: style), width: width)
    )
  }

  static func height(_ part: CardPart, width: CGFloat, style: Style) -> CGFloat {
    let (title, about) = texts(part, width: width, style: style)
    return max(title.size.height + (about?.size.height ?? 0), 44)
  }

  init(_ part: CardPart, style: Style, frame: CGRect) {
    super.init(frame: frame)
    pressScale = 0.985
    let (title, about) = LinkView.texts(part, width: frame.width, style: style)
    let top = ((frame.height - title.size.height - (about?.size.height ?? 0)) / 2).rounded()
    title.put(in: self, x: 0, y: top)
    about?.put(in: self, x: 0, y: top + title.size.height)
    accessibilityTraits = .link
    accessibilityLabel = [part.label, part.text.isEmpty ? nil : part.text].compactMap { $0 }.joined(separator: ", ")
  }

  required init?(coder: NSCoder) { nil }
}
