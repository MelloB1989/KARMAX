import UIKit

/// Where one writes. A pane of glass that grows with the text; its button sends,
/// or stops the agent when there is nothing to send and it can be stopped.
@MainActor
final class Composer: UIView, UIGestureRecognizerDelegate {
  private enum Face { case send, stop }

  let field = Field()
  private let glass = Glass(interactive: true)
  private let note = UILabel()
  private let counter = UILabel()
  private let button = PressControl()
  private let plus = PressControl()
  private let plusSign = UIImageView()
  /// Over the plus when there is more than one thing to choose: only UIKit's own button opens a menu.
  private let plusMenu = UIButton(type: .custom)
  private var options: [AttachOption] = []
  private let tray = Tray()
  private var files: [FieldFile] = []
  /// As the host has them, with those that are named in a message.
  private var given: [FieldFile] = []
  /// Named in a message already; the host takes them away in a moment.
  private var gone: Set<String> = []
  /// Send was pressed, and goes once the files are there.
  private var waits = false
  private let ring = Ring(colour: .clear, still: false)
  private var hostNote: String?
  private let disc = UIView()
  private let chooser = UIButton(type: .system)
  private var choices: [Choice] = []
  private var shownChoice: String?
  private var signs: [Face: UIImageView] = [:]
  private var face = Face.send
  private var style: Style?
  private var words: JSON = [:]
  private var most: Int?

  private(set) var enabled = true
  private(set) var canStop = false
  /// Words are still being drawn, though the server may be done.
  var writing = false { didSet { if writing != oldValue { refresh(animated: window != nil) } } }

  var onSend: ((String, [ChatFile]) -> Void)?
  var onStop: (() -> Void)?
  var onAttach: ((String?) -> Void)?
  var onFile: ((String) -> Void)?
  var onFileRemove: ((String) -> Void)?
  var onFileRetry: ((String) -> Void)?
  var onChoice: ((String, String) -> Void)?
  var onText: ((String) -> Void)?
  var onHeight: (() -> Void)?

  init() {
    super.init(frame: .zero)
    addSubview(note)
    addSubview(glass)
    glass.content.addSubview(field)
    glass.content.addSubview(counter)
    glass.content.addSubview(button)
    glass.content.addSubview(plus)
    plusSign.contentMode = .center
    plus.addSubview(plusSign)
    plus.pressScale = 0.88
    plus.onTap = { [weak self] in self?.onAttach?(nil) }
    glass.content.addSubview(plusMenu)
    plusMenu.showsMenuAsPrimaryAction = true
    plusMenu.preferredMenuElementOrder = .fixed
    glass.content.addSubview(tray)
    tray.onOpen = { [weak self] in self?.onFile?($0) }
    tray.onRemove = { [weak self] in self?.onFileRemove?($0) }
    tray.onRetry = { [weak self] in self?.onFileRetry?($0) }
    glass.content.addSubview(chooser)
    chooser.showsMenuAsPrimaryAction = true
    for one in [plusMenu, chooser] { one.isPointerInteractionEnabled = true }
    // It opens upwards, where the system would turn the order round.
    chooser.preferredMenuElementOrder = .fixed
    chooser.contentHorizontalAlignment = .leading
    chooser.titleLabel?.lineBreakMode = .byTruncatingTail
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
    disc.addSubview(ring)
    button.onTap = { [weak self] in self?.tapped() }
    field.onChange = { [weak self] in self?.typed() }
    field.onReturn = { [weak self] in
      // A key that is held down comes again and again; only a press on the button takes it back.
      guard let self, !self.waits else { return }
      self.sendNow()
    }
    // Everything on the pane that is not the button leads into the field.
    let tap = UITapGestureRecognizer(target: self, action: #selector(focusField))
    tap.delegate = self
    glass.content.addGestureRecognizer(tap)
  }

  required init?(coder: NSCoder) { nil }

  @objc private func focusField() { field.becomeFirstResponder() }

  /// A recogniser takes the touch from a control of our own; only UIKit's buttons are spared.
  func gestureRecognizer(_ gestureRecognizer: UIGestureRecognizer, shouldReceive touch: UITouch) -> Bool {
    !(touch.view is UIControl)
  }

  func apply(_ composer: JSON, style: Style, words: JSON) {
    let anew = self.style !== style
    self.style = style
    self.words = words
    enabled = composer["enabled"] == nil || Reader.bool(composer["enabled"])
    canStop = Reader.bool(composer["canStop"])
    plus.isHidden = !Reader.bool(composer["canAttach"])
    plus.accessibilityLabel = Reader.string(words["attach"])
    plusSign.tintColor = style.palette.muted
    plusSign.image = UIImage(
      systemName: "plus", withConfiguration: UIImage.SymbolConfiguration(pointSize: min(style.font(.body).pointSize, 24) * 1.1, weight: .regular))
    let before = options
    options = Reader.attach(composer["attach"])
    plusMenu.isHidden = plus.isHidden || options.isEmpty
    plus.isAccessibilityElement = plusMenu.isHidden
    plusMenu.accessibilityLabel = plus.accessibilityLabel
    // One that is open stays open while an upload goes on.
    if anew || options != before { plusMenu.menu = UIMenu(children: options.map { option in
      let sign = ["photos": "photo.on.rectangle", "camera": "camera", "file": "folder"][option.icon] ?? "paperclip"
      return UIAction(title: option.label, image: UIImage(systemName: sign)) { [weak self] _ in self?.onAttach?(option.id) }
    }) }
    field.takesFiles = !plus.isHidden
    given = Reader.fieldFiles(composer["files"])
    gone.formIntersection(given.map(\.file.id))
    files = given.filter { !gone.contains($0.file.id) }
    tray.set(files, style: style, words: words, anew: anew)
    ring.tint(style.palette.onAccent)
    most = Reader.number(composer["max"]).map { Int($0) }
    glass.apply(style)
    field.apply(style, hint: Reader.string(composer["placeholder"]))
    hostNote = composer["note"] as? String
    note.font = style.font(enabled ? .small : .body)
    note.textColor = style.palette.muted
    counter.font = style.digits(.small)
    let size = style.font(.body).pointSize
    signs[.send]?.image = UIImage(
      systemName: "arrow.up", withConfiguration: UIImage.SymbolConfiguration(pointSize: min(size, 24), weight: .bold))
    signs[.stop]?.image = UIImage(
      systemName: "stop.fill", withConfiguration: UIImage.SymbolConfiguration(pointSize: min(size, 24) * 0.8, weight: .bold))
    choose(from: Choice.read(composer["choices"]), style: style)
    glass.isHidden = !enabled
    if !enabled, field.isFirstResponder { field.resignFirstResponder() }
    if waits, enabled, Uploads.of(files) == .ready { return sendNow() }
    if Uploads.of(files) == .failed { waits = false }
    refresh(animated: window != nil)
    setNeedsLayout()
    onHeight?()
  }

  // MARK: Size

  private var pad: CGFloat { 14 }
  private var side: CGFloat { min(style?.space(36) ?? 36, 44) }
  private var room: CGFloat { side + 16 }
  /// Where the text begins.
  private var left: CGFloat { plus.isHidden || !choices.isEmpty ? 20 : 48 }
  /// With choices all buttons stand in a row of their own, and the text has the
  /// whole width.
  private var textWidth: CGFloat { choices.isEmpty ? room + 4 : 20 }
  private var row: CGFloat { choices.isEmpty ? 0 : max(side + 16, 48) }

  private func noteHeight(_ width: CGFloat) -> CGFloat {
    guard let text = note.text, !text.isEmpty else { return 0 }
    return ceil(note.sizeThatFits(CGSize(width: width - 32, height: .greatestFiniteMagnitude)).height) + (enabled ? 8 : 24)
  }

  func height(_ width: CGFloat) -> CGFloat {
    let above = noteHeight(width)
    guard enabled else { return max(above, 44) }
    return above + tray.wanted + max(field.wanted(width - left - textWidth) + (row > 0 ? pad + row : pad * 2), side + 16)
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    let above = noteHeight(bounds.width)
    note.frame = CGRect(x: 16, y: 0, width: bounds.width - 32, height: max(above - (enabled ? 8 : 0), 0))
    guard enabled, let style else { return }
    glass.frame = CGRect(x: 0, y: above, width: bounds.width, height: bounds.height - above)
    glass.round(min(style.radius.field, glass.bounds.height / 2))
    let top = tray.wanted
    tray.frame = CGRect(x: 0, y: 0, width: glass.bounds.width, height: top)
    field.frame = CGRect(
      x: left, y: top + pad, width: glass.bounds.width - left - textWidth,
      height: glass.bounds.height - top - (row > 0 ? pad + row : pad * 2))
    let touch: CGFloat = max(side + 16, 48)
    button.bounds = CGRect(x: 0, y: 0, width: touch, height: touch)
    button.center = CGPoint(x: glass.bounds.width - 8 - side / 2, y: glass.bounds.height - 8 - side / 2)
    disc.bounds = CGRect(x: 0, y: 0, width: side, height: side)
    disc.center = CGPoint(x: touch / 2, y: touch / 2)
    disc.layer.cornerRadius = side / 2
    signs.values.forEach {
      $0.bounds = disc.bounds
      $0.center = CGPoint(x: side / 2, y: side / 2)
    }
    ring.center = CGPoint(x: side / 2, y: side / 2)
    plus.frame = CGRect(x: 0, y: glass.bounds.height - (side + 16), width: 48, height: side + 16)
    plusSign.frame = plus.bounds
    plusMenu.frame = plus.frame
    let last = glass.bounds.height - row
    counter.frame = row > 0
      ? CGRect(x: glass.bounds.width - room - 96, y: last, width: 88, height: row)
      : CGRect(x: glass.bounds.width - 100, y: 8, width: 88, height: style.line(.small))
    chooser.isHidden = row == 0
    let begin: CGFloat = plus.isHidden ? 20 : 48
    let most = max(glass.bounds.width - begin - room - (counter.alpha > 0 ? 100 : 4), 44)
    // As wide as its word, and never narrower than a finger.
    let word = ceil(chooser.titleLabel?.intrinsicContentSize.width ?? 0)
    chooser.frame = CGRect(x: begin, y: last, width: min(max(word + 8, 44), most), height: row)
  }

  // MARK: Choices

  private func choose(from new: [Choice], style: Style) {
    choices = new
    let word = Choice.summary(new)
    if window != nil, let old = shownChoice, !old.isEmpty, old != word {
      let leaving = UILabel(frame: chooser.frame)
      leaving.text = old
      leaving.font = chooser.titleLabel?.font
      leaving.textColor = style.palette.muted
      glass.content.addSubview(leaving)
      let line = style.line(.small)
      Roll.out(leaving, height: line, style) { leaving.removeFromSuperview() }
      Roll.in(chooser, height: line, style)
    }
    shownChoice = word
    UIView.performWithoutAnimation {
      chooser.titleLabel?.font = style.font(.medium).withSize(style.font(.small).pointSize)
      chooser.tintColor = style.palette.muted
      chooser.setTitle(word, for: .normal)
      chooser.layoutIfNeeded()
    }
    chooser.accessibilityLabel = new.map(\.label).joined(separator: ", ")
    chooser.accessibilityValue = word
    guard !new.isEmpty else { chooser.menu = nil; return }
    let groups = new.map { choice in
      UIMenu(
        title: choice.label, options: [.displayInline, .singleSelection],
        children: choice.options.map { option in
          let action = UIAction(title: option.label, state: option.id == choice.value ? .on : .off) { [weak self] _ in
            // The tick moves when the host has taken it.
            if option.id != choice.value { self?.onChoice?(choice.id, option.id) }
          }
          action.subtitle = option.note
          return action
        })
    }
    chooser.menu = UIMenu(title: canStop ? Reader.string(words["nextAnswer"]) : "", children: groups)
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

  /// The words of a message that did not go, and what it took along. What waited for its files
  /// here does not go with them: nobody pressed for that.
  func restore(_ text: String) {
    waits = false
    if !gone.isEmpty, let style {
      gone = []
      files = given
      tray.set(files, style: style, words: words, anew: false)
      setNeedsLayout()
    }
    set(text)
  }

  private func refresh(animated: Bool) {
    guard let style else { return }
    if clean.isEmpty, files.isEmpty { waits = false }
    let empty = clean.isEmpty && files.isEmpty
    let new: Face = empty && (canStop || writing) ? .stop : .send
    let ready = new == .stop || (!empty && !tooLong)
    // On its way out it keeps the sign it had.
    if ready { face = new }
    let shown = face
    let waiting = waits && new == .send && Uploads.of(files) == .waits
    note.text = !(hostNote ?? "").isEmpty || !enabled ? hostNote
      : waiting ? Reader.string(words["filesWait"])
      : Uploads.of(files) == .failed ? Reader.string(words["filesFailed"]) : nil
    ring.isHidden = !waiting
    button.accessibilityValue = waiting ? note.text : nil
    button.isUserInteractionEnabled = ready
    button.accessibilityLabel = Reader.string(words[new == .stop ? "stop" : "send"])
    button.accessibilityTraits = ready ? .button : [.button, .notEnabled]
    let change = {
      self.disc.backgroundColor = style.palette.accent
      self.disc.alpha = ready ? 1 : 0
      self.disc.transform = ready || style.reduceMotion ? .identity : CGAffineTransform(scaleX: 0.5, y: 0.5)
      for (key, sign) in self.signs {
        sign.tintColor = style.palette.onAccent
        sign.alpha = key == shown && !waiting ? 1 : 0
        sign.transform = key == shown || style.reduceMotion ? .identity
          : key == .send ? CGAffineTransform(translationX: 0, y: -16).scaledBy(x: 0.4, y: 0.4)
          : CGAffineTransform(rotationAngle: -.pi / 2).scaledBy(x: 0.3, y: 0.3)
      }
    }
    if animated { Motion.spring(style, 0.3, change) } else { change() }
    if let most, clean.count > most * 9 / 10 {
      counter.text = "\(clean.count) / \(most)"
      counter.textColor = tooLong ? style.palette.broken : style.palette.muted
      counter.alpha = 1
    } else {
      counter.alpha = 0
    }
    setNeedsLayout()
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
    guard enabled, !clean.isEmpty || !files.isEmpty, !tooLong else { return }
    let uploads = Uploads.of(files)
    guard uploads == .ready else {
      // A second tap takes it back.
      waits = uploads == .waits && !waits
      refresh(animated: true)
      onHeight?()
      if UIAccessibility.isVoiceOverRunning, let said = note.text { UIAccessibility.post(notification: .announcement, argument: said) }
      return
    }
    waits = false
    let sent = files.map(\.file)
    gone.formUnion(sent.map(\.id))
    files = []
    if let style { tray.set([], style: style, words: words, anew: false) }
    onSend?(clean, sent)
  }

  func thumbnail(_ file: String) -> UIView? { tray.thumbnail(file) }

  /// Where the written text begins, for the moment it takes off.
  func lift(in view: UIView) -> CGPoint {
    field.convert(CGPoint(x: 0, y: field.contentOffset.y + field.textContainerInset.top), to: view)
  }
}
