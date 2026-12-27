import UIKit

/// Where one writes. A pane of glass that grows with the text; its button sends,
/// or stops the agent when there is nothing to send and it can be stopped.
@MainActor
final class Composer: UIView {
  private enum Face { case send, stop }

  let field = Field()
  private let glass = Glass(interactive: true)
  private let note = UILabel()
  private let counter = UILabel()
  private let button = PressControl()
  private let disc = UIView()
  private var signs: [Face: UIImageView] = [:]
  private var face = Face.send
  private var style: Style?
  private var words: JSON = [:]
  private var most: Int?

  private(set) var enabled = true
  private(set) var canStop = false

  var onSend: ((String) -> Void)?
  var onStop: (() -> Void)?
  var onText: ((String) -> Void)?
  var onHeight: (() -> Void)?

  init() {
    super.init(frame: .zero)
    addSubview(note)
    addSubview(glass)
    glass.content.addSubview(field)
    glass.content.addSubview(counter)
    glass.content.addSubview(button)
    note.numberOfLines = 0
    note.textAlignment = .center
    counter.textAlignment = .right
    counter.alpha = 0
    disc.isUserInteractionEnabled = false
    button.addSubview(disc)
    button.pressScale = 0.88
    for face in [Face.send, .stop] {
      let sign = UIImageView()
      sign.contentMode = .center
      disc.addSubview(sign)
      signs[face] = sign
    }
    button.onTap = { [weak self] in self?.tapped() }
    field.onChange = { [weak self] in self?.typed() }
    field.onReturn = { [weak self] in self?.sendNow() }
    // Everything on the pane that is not the button leads into the field.
    glass.content.addGestureRecognizer(UITapGestureRecognizer(target: self, action: #selector(focusField)))
  }

  required init?(coder: NSCoder) { nil }

  @objc private func focusField() { field.becomeFirstResponder() }

  func apply(_ composer: JSON, style: Style, words: JSON) {
    self.style = style
    self.words = words
    enabled = composer["enabled"] == nil || Reader.bool(composer["enabled"])
    canStop = Reader.bool(composer["canStop"])
    most = Reader.number(composer["max"]).map { Int($0) }
    glass.apply(style)
    field.apply(style, hint: Reader.string(composer["placeholder"]))
    note.text = composer["note"] as? String
    note.font = style.font(enabled ? .small : .body)
    note.textColor = style.palette.muted
    counter.font = style.digits(.small)
    let size = style.font(.body).pointSize
    signs[.send]?.image = UIImage(
      systemName: "arrow.up", withConfiguration: UIImage.SymbolConfiguration(pointSize: min(size, 24), weight: .bold))
    signs[.stop]?.image = UIImage(
      systemName: "stop.fill", withConfiguration: UIImage.SymbolConfiguration(pointSize: min(size, 24) * 0.8, weight: .bold))
    glass.isHidden = !enabled
    if !enabled, field.isFirstResponder { field.resignFirstResponder() }
    refresh(animated: window != nil)
    setNeedsLayout()
    onHeight?()
  }

  // MARK: Size

  private var pad: CGFloat { 12 }
  private var side: CGFloat { min(style?.space(34) ?? 34, 44) }
  private var room: CGFloat { side + 14 }

  private func noteHeight(_ width: CGFloat) -> CGFloat {
    guard let text = note.text, !text.isEmpty else { return 0 }
    return ceil(note.sizeThatFits(CGSize(width: width - 32, height: .greatestFiniteMagnitude)).height) + (enabled ? 8 : 24)
  }

  func height(_ width: CGFloat) -> CGFloat {
    let above = noteHeight(width)
    guard enabled else { return max(above, 44) }
    return above + max(field.wanted(width - 18 - room - 4) + pad * 2, side + 14)
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    let above = noteHeight(bounds.width)
    note.frame = CGRect(x: 16, y: 0, width: bounds.width - 32, height: max(above - (enabled ? 8 : 0), 0))
    guard enabled, let style else { return }
    glass.frame = CGRect(x: 0, y: above, width: bounds.width, height: bounds.height - above)
    glass.round(min(style.radius.field, glass.bounds.height / 2))
    field.frame = CGRect(x: 18, y: pad, width: glass.bounds.width - 18 - room - 4, height: glass.bounds.height - pad * 2)
    let touch: CGFloat = max(side + 14, 48)
    button.bounds = CGRect(x: 0, y: 0, width: touch, height: touch)
    button.center = CGPoint(x: glass.bounds.width - 7 - side / 2, y: glass.bounds.height - 7 - side / 2)
    disc.frame = CGRect(x: (touch - side) / 2, y: (touch - side) / 2, width: side, height: side)
    disc.layer.cornerRadius = side / 2
    signs.values.forEach {
      $0.bounds = disc.bounds
      $0.center = CGPoint(x: side / 2, y: side / 2)
    }
    counter.frame = CGRect(x: glass.bounds.width - 100, y: 8, width: 88, height: style.line(.small))
  }

  // MARK: State

  private var clean: String { field.text.trimmingCharacters(in: .whitespacesAndNewlines) }
  private var tooLong: Bool { most.map { clean.count > $0 } ?? false }

  private func typed() {
    onText?(field.text)
    refresh(animated: true)
    onHeight?()
  }

  func set(_ text: String) {
    field.set(text)
    refresh(animated: window != nil)
    onHeight?()
  }

  private func refresh(animated: Bool) {
    guard let style else { return }
    let empty = clean.isEmpty
    let new: Face = empty && canStop ? .stop : .send
    let ready = new == .stop || (!empty && !tooLong)
    face = new
    button.isUserInteractionEnabled = ready
    button.accessibilityLabel = Reader.string(words[new == .stop ? "stop" : "send"])
    button.accessibilityTraits = ready ? .button : [.button, .notEnabled]
    let change = {
      self.disc.backgroundColor = ready ? style.palette.accent : style.palette.text.withAlphaComponent(0.08)
      for (key, sign) in self.signs {
        sign.tintColor = ready ? style.palette.onAccent : style.palette.muted
        sign.alpha = key == new ? 1 : 0
        sign.transform = key == new || style.reduceMotion ? .identity : CGAffineTransform(scaleX: 0.3, y: 0.3)
      }
    }
    if animated { Motion.spring(style, 0.32, damping: 0.75, change) } else { change() }
    if let most, clean.count > most * 9 / 10 {
      counter.text = "\(clean.count) / \(most)"
      counter.textColor = tooLong ? style.palette.broken : style.palette.muted
      counter.alpha = 1
    } else {
      counter.alpha = 0
    }
  }

  private func tapped() {
    if face == .stop {
      Haptic.send()
      onStop?()
    } else {
      sendNow()
    }
  }

  private func sendNow() {
    guard enabled, !clean.isEmpty, !tooLong else { return }
    onSend?(clean)
  }

  /// The written text as it stands there, for the moment it takes off.
  func lift(in view: UIView) -> (picture: UIView?, origin: CGPoint) {
    let inset = field.textContainerInset.top
    let origin = field.convert(CGPoint(x: 0, y: field.contentOffset.y + inset), to: view)
    let area = CGRect(x: 0, y: field.contentOffset.y, width: field.bounds.width, height: field.bounds.height)
    let tint = field.tintColor
    // Without the caret.
    field.tintColor = .clear
    let picture = field.resizableSnapshotView(from: area, afterScreenUpdates: false, withCapInsets: .zero)
    field.tintColor = tint
    return (picture, CGPoint(x: origin.x, y: origin.y - inset))
  }
}
