import UIKit

/// Something to look at and decide: what it says now, what it would say.
@MainActor
final class CardRow: BoxRow {
  private struct Line {
    var box: TextBox
    var at: CGPoint
    /// The ground behind it, for what a change adds.
    var ground: CGRect?
  }

  private var lines: [Line] = []
  private var links: [(part: CardPart, frame: CGRect)] = []
  private var buttonsAt: CGPoint?
  private var signAt: CGRect?
  private var tapped: String?
  /// Green stays only for the moment in which it was done.
  private var fresh = false

  private var parts: (change: Bool, title: String, detail: String?, parts: [CardPart], actions: [CardAction], state: Item.CardState?, note: String?) {
    guard case .card(let change, let title, let detail, let parts, let actions, let state, let note) = item.content else {
      return (false, "", nil, [], [], nil, nil)
    }
    return (change, title, detail, parts, actions, state, note)
  }

  private var pad: CGFloat { 18 }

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
    if case .card(_, _, _, _, _, let before, _) = old.content, before != .done, parts.state == .done {
      fresh = true
      DispatchQueue.main.asyncAfter(deadline: .now() + 2.4) { [weak self] in
        guard let self else { return }
        self.fresh = false
        if self.view != nil { self.refresh(animated: true) }
      }
    }
    if parts.state != .busy { tapped = nil }
    refresh(animated: true)
  }

  override func dress(_ ground: UIView) {
    ground.backgroundColor = style.palette.raised
    ground.layer.cornerRadius = style.radius.card
    ground.layer.cornerCurve = .continuous
    ground.clipsToBounds = true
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
    var y = style.space(17)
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
    for part in p.parts {
      y += style.space(14)
      switch part.kind {
      case .text: add(text(part.text, .body, style.palette.text))
      case .before:
        if let label = part.label { add(text(label, .small, style.palette.muted)); y += 3 }
        let struck = NSMutableAttributedString(attributedString: text(part.text, .body, style.palette.muted))
        struck.addAttributes(
          [.strikethroughStyle: NSUnderlineStyle.single.rawValue, .strikethroughColor: style.palette.muted.withAlphaComponent(0.7)],
          range: NSRange(location: 0, length: struck.length))
        add(struck)
      case .after:
        if let label = part.label { add(text(label, .small, style.palette.muted)); y += 6 }
        let box = TextBox(text(part.text, .body, style.palette.onAdded), width: inner)
        // The ground reaches a little to both sides, the text keeps its edge.
        let ground = CGRect(x: pad - 10, y: y, width: inner + 20, height: box.size.height + style.space(16))
        lines.append(Line(box: box, at: CGPoint(x: pad, y: y + style.space(8)), ground: ground))
        y += ground.height
      case .facts:
        let labels = part.facts.map { TextBox(text($0[0], .small, style.palette.muted), width: inner * 0.42) }
        let left = (labels.map(\.size.width).max() ?? 0) + 14
        for (index, fact) in part.facts.enumerated() {
          let value = NSMutableAttributedString(attributedString: text(fact[1], .body, style.palette.text))
          value.addAttribute(.font, value: style.digits(.body), range: NSRange(location: 0, length: value.length))
          let box = TextBox(value, width: inner - left)
          let height = max(labels[index].size.height, box.size.height)
          let lift = (style.line(.body) - style.line(.small)) / 2
          lines.append(Line(box: labels[index], at: CGPoint(x: pad, y: y + lift)))
          lines.append(Line(box: box, at: CGPoint(x: pad + left, y: y)))
          y += height + (index < part.facts.count - 1 ? 4 : 0)
        }
      case .link:
        let height = LinkView.height(part, width: inner + 16, style: style)
        links.append((part, CGRect(x: pad - 8, y: y, width: inner + 16, height: height)))
        y += height
      }
    }
    if let note = p.note, !note.isEmpty {
      y += style.space(14)
      let side = p.state == .done || p.state == .failed ? style.space(24) : 0
      if side > 0 { signAt = CGRect(x: pad, y: y, width: side - 6, height: style.line(.body)) }
      add(text(note, .body, p.state == .failed ? style.palette.broken : fresh ? style.palette.done : style.palette.muted), x: side)
    }
    if showsActions {
      y += style.space(18)
      buttonsAt = CGPoint(x: pad, y: y)
      y += WordButton.arrange(buttons(), width: inner, place: false)
      return y + pad
    }
    return y + style.space(17)
  }

  override func estimate(_ width: CGFloat) -> CGFloat { style.space(120) + CGFloat(parts.parts.count) * style.space(60) }

  override func build(on content: UIView) {
    for line in lines {
      if let frame = line.ground {
        let ground = UIView(frame: frame)
        ground.backgroundColor = style.palette.added
        ground.layer.cornerRadius = min(style.radius.code, 12)
        ground.layer.cornerCurve = .continuous
        content.addSubview(ground)
      }
      let canvas = line.box.put(in: content, x: line.at.x, y: line.at.y)
      canvas.isAccessibilityElement = true
      canvas.accessibilityLabel = line.box.layout.text.string
    }
    for link in links {
      let view = LinkView(link.part, style: style, frame: link.frame)
      view.onTap = { [weak self] in if let url = link.part.url { self?.host.send("onLink", ["url": url]) } }
      content.addSubview(view)
    }
    if let signAt {
      let sign = UIImageView(frame: signAt)
      let failed = parts.state == .failed
      sign.contentMode = .left
      sign.image = UIImage(
        systemName: failed ? "exclamationmark.circle" : "checkmark",
        withConfiguration: UIImage.SymbolConfiguration(pointSize: style.font(.small).pointSize * 1.1, weight: .semibold))
      sign.tintColor = failed ? style.palette.broken : fresh ? style.palette.done : style.palette.muted
      content.addSubview(sign)
    }
    if let buttonsAt {
      let made = buttons()
      _ = WordButton.arrange(made, width: width - gutter * 2 - pad * 2, place: true, at: buttonsAt)
      made.forEach(content.addSubview)
    }
    if content.interactions.isEmpty { addMenu(to: content) }
  }

  override var lifted: UIView? { ground }

  private func tap(_ action: CardAction) {
    guard tapped == nil, parts.state != .busy else { return }
    if action.main { Haptic.approve() }
    host.send("onAction", ["item": item.id, "action": action.id])
  }
}

/// A link within a card: its title, one line about it, and an arrow.
@MainActor
private final class LinkView: PressControl {
  private static func texts(_ part: CardPart, width: CGFloat, style: Style) -> (TextBox, TextBox?) {
    let room = width - 12 - style.space(34)
    return (
      TextBox(Typeset.plain(part.label ?? part.url ?? "", .medium, colour: style.palette.accent, style: style), width: room),
      part.text.isEmpty ? nil : TextBox(Typeset.plain(part.text, .small, colour: style.palette.muted, style: style), width: room, lines: 2)
    )
  }

  static func height(_ part: CardPart, width: CGFloat, style: Style) -> CGFloat {
    let (title, about) = texts(part, width: width, style: style)
    return max(title.size.height + (about?.size.height ?? 0) + style.space(18), 44)
  }

  init(_ part: CardPart, style: Style, frame: CGRect) {
    super.init(frame: frame)
    pressScale = 0.985
    backgroundColor = style.palette.surface
    layer.cornerRadius = min(style.radius.code, 14)
    layer.cornerCurve = .continuous
    let (title, about) = LinkView.texts(part, width: frame.width, style: style)
    let top = ((frame.height - title.size.height - (about?.size.height ?? 0)) / 2).rounded()
    title.put(in: self, x: 12, y: top)
    about?.put(in: self, x: 12, y: top + title.size.height)
    let arrow = UIImageView(frame: CGRect(x: frame.width - style.space(34), y: 0, width: style.space(26), height: frame.height))
    arrow.contentMode = .center
    arrow.tintColor = style.palette.muted
    arrow.image = UIImage(
      systemName: "arrow.up.right",
      withConfiguration: UIImage.SymbolConfiguration(pointSize: style.font(.small).pointSize * 0.9, weight: .semibold))
    addSubview(arrow)
    accessibilityTraits = .link
    accessibilityLabel = [part.label, part.text.isEmpty ? nil : part.text].compactMap { $0 }.joined(separator: ", ")
  }

  required init?(coder: NSCoder) { nil }
}
