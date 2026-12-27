import UIKit

/// One sentence in its place, with what can be done about it.
@MainActor
final class NoticeRow: BoxRow {
  private var box: TextBox?
  private var button: CGRect?

  private var parts: (text: String, tone: Tone, action: CardAction?) {
    guard case .notice(let text, let tone, let action) = item.content else { return ("", .plain, nil) }
    return (text, tone, action)
  }

  override var plain: String { parts.text }
  override func changed(from old: Item) { refresh(animated: true) }

  private var indent: CGFloat { parts.tone == .plain ? 0 : style.space(18) }

  override func layout(_ width: CGFloat) -> CGFloat {
    let inner = width - gutter * 2
    let made = TextBox(Typeset.plain(parts.text, .tight, colour: style.palette.muted, style: style), width: inner - indent)
    box = made
    var y = made.size.height
    button = nil
    if let action = parts.action {
      let size = TextBox(Typeset.plain(action.label, .tightMedium, style: style), width: inner - indent).size
      button = CGRect(x: indent, y: y, width: size.width, height: max(size.height, 44))
      y += max(size.height, 44)
    }
    return y
  }

  override func build(on content: UIView) {
    if parts.tone != .plain {
      let point = UIView(frame: CGRect(x: 1, y: (style.line(.tight) - 8) / 2, width: 8, height: 8))
      point.layer.cornerRadius = 4
      point.backgroundColor = parts.tone == .waiting ? style.palette.waiting : style.palette.broken
      content.addSubview(point)
    }
    if let canvas = box?.put(in: content, x: indent, y: 0) {
      canvas.isAccessibilityElement = true
      canvas.accessibilityLabel = parts.text
    }
    if let button, let action = parts.action {
      let view = PressControl(frame: button)
      let words = TextBox(Typeset.plain(action.label, .tightMedium, style: style), width: button.width + 1)
      words.put(in: view, x: 0, y: ((button.height - words.size.height) / 2).rounded())
      view.accessibilityLabel = action.label
      view.onTap = { [weak self] in
        guard let self else { return }
        self.host.send("onAction", ["item": self.item.id, "action": action.id])
      }
      content.addSubview(view)
    }
  }
}

/// "Yesterday", between two days.
@MainActor
final class DayRow: BoxRow {
  private var box: TextBox?

  private var text: String {
    guard case .day(let text) = item.content else { return "" }
    return text
  }

  override var plain: String { text }
  override func changed(from old: Item) { refresh(animated: false) }

  override func layout(_ width: CGFloat) -> CGFloat {
    let made = TextBox(Typeset.plain(text, .small, colour: style.palette.muted, style: style), width: width - gutter * 2)
    box = made
    return made.size.height
  }

  override func build(on content: UIView) {
    guard let box else { return }
    let canvas = box.put(in: content, x: ((width - gutter * 2 - box.size.width) / 2).rounded(), y: 0)
    canvas.isAccessibilityElement = true
    canvas.accessibilityLabel = text
    canvas.accessibilityTraits = .header
  }
}
