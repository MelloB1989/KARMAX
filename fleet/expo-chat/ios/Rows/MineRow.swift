import UIKit

/// A person's words: a compact bubble, on the right in its own colour for the reader's, on the
/// left on a quiet ground for another person's.
@MainActor
final class MineRow: Row {
  private var box: TextBox?
  private var author: TextBox?
  private var bubble = CGRect.zero
  private var filesBox: FilesBox?
  private weak var bubbleView: BubbleView?
  private weak var note: UILabel?
  /// "Sending" is only said when it takes long enough to be worth a word.
  private var slow = false
  private var timer: DispatchWorkItem?
  /// Somebody asked to see all of it. The row keeps that for as long as the chat is there.
  private(set) var isOpen = false
  /// The cut, when there is something to cut: where the text ends then.
  private var cut: CGFloat?
  /// What can be read of it while it is cut, for the screen reader.
  private var beginning = ""
  /// It is on its way between the two; what it shows stays until it is there.
  private var turning = false
  /// What `box` was laid out for: a word below the bubble does not do it again.
  private var laid: (width: CGFloat, open: Bool)?

  private var isCut: Bool { cut != nil && !isOpen }

  private var parts: (text: String, author: String?, state: Item.SendState) {
    guard case .mine(let text, let author, let state, _, _) = item.content else { return ("", nil, .sent) }
    return (text, author, state)
  }

  private var files: [ChatFile] {
    guard case .mine(_, _, _, let files, _) = item.content else { return [] }
    return files
  }

  var isTheirs: Bool { MineRow.isOthers(item) }

  private static func isOthers(_ item: Item) -> Bool {
    guard case .mine(_, _, _, _, let theirs) = item.content else { return false }
    return theirs
  }

  private var ink: UIColor { isTheirs ? style.palette.text : style.palette.onMine }
  private var ground: [UIColor] { isTheirs ? [style.palette.surface] : style.palette.mine }

  /// Where something of this width begins, `inset` in from the edge of the row's own side.
  private func left(_ wide: CGFloat, _ inset: CGFloat = 0) -> CGFloat {
    isTheirs ? gutter + inset : width - gutter - inset - wide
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
    guard case .mine(let text, let author, _, let before, _) = old.content else { return }
    // Other names for the same files move nothing.
    if text != parts.text || author != parts.author || MineRow.isOthers(old) != isTheirs || before.map(\.isPicture) != files.map(\.isPicture) {
      restyle()
      resize(animated: false)
      return
    }
    if before != files {
      bubbleView?.files?.become(files)
      fill()
    }
    resize(animated: true)
    showNote()
    speak()
  }

  /// Shows the pictures that are on the device and asks for the others.
  func fill() {
    guard let view = bubbleView?.files else { return }
    host.want(view.fill(host.pictures))
  }

  func thumbnail(_ file: String) -> UIView? { bubbleView?.files?.tiles.first { $0.file.id == file } }

  private func open(_ file: ChatFile) { host.send("onFile", ["file": file.id, "item": item.id]) }

  /// A message that is cut says how it begins, and that there is more.
  private func speak() {
    guard let bubbleView else { return }
    bubbleView.accessibilityLabel = ([
      parts.author ?? Reader.string(words["you"]), isCut ? beginning : parts.text,
    ].compactMap { $0 }.filter { !$0.isEmpty } + files.map { "\($0.name) \(Reader.size($0.size, words))" } + [noteText?.0].compactMap { $0 }).joined(separator: ", ")
    bubbleView.accessibilityTraits = .staticText
    bubbleView.accessibilityHint = nil
    let opens = files.map { file in
      UIAccessibilityCustomAction(name: Reader.named(words, "openFile", file)) { [weak self] _ in
        self?.open(file)
        return true
      }
    }
    bubbleView.accessibilityCustomActions = opens
    bubbleView.onActivate = nil
    if let first = files.first, cut == nil, parts.state != .failed {
      bubbleView.accessibilityHint = Reader.named(words, "openFile", first)
      bubbleView.onActivate = { [weak self] in
        self?.open(first)
        return true
      }
    }
    if parts.state == .failed {
      // A double tap sends it again, wherever the finger is; the actions open and unfold it.
      bubbleView.accessibilityTraits = .button
      bubbleView.onActivate = { [weak self] in
        guard let self else { return false }
        self.host.send("onRetry", ["id": self.item.id])
        return true
      }
    }
    guard cut != nil else { return }
    let turn: () -> Bool = { [weak self] in
      guard let self else { return false }
      self.host.turn(self)
      return true
    }
    bubbleView.accessibilityCustomActions = [
      UIAccessibilityCustomAction(name: Reader.string(words[isOpen ? "showLess" : "showAll"])) { _ in turn() }
    ] + opens
    guard parts.state != .failed else { return }
    if !isOpen { bubbleView.accessibilityHint = Reader.string(words["shortened"]) }
    bubbleView.onActivate = turn
  }

  override func reset() { box = nil; author = nil; laid = nil; turning = false }

  static func pad(_ style: Style) -> CGSize { CGSize(width: 16, height: style.space(10)) }

  override func layout(_ width: CGFloat) -> CGFloat {
    let pad = MineRow.pad(style)
    let most = ((width - gutter * 2) * 0.82).rounded()
    let inner = most - pad.width * 2
    let box: TextBox
    if let known = self.box, let laid, laid == (inner, isOpen) { box = known } else { box = measured(inner) }
    laid = (inner, isOpen)
    self.box = box
    var y: CGFloat = 0
    if let name = parts.author {
      author = TextBox(Typeset.plain(name, .small, colour: style.palette.muted, style: style), width: most, lines: 1)
      y = author!.size.height + 4
    }
    // The pictures are not there yet, but the room for them is.
    let shelf = files.isEmpty ? nil : FilesBox(files, room: most - FilesView.inset * 2, card: FileTile.height(style))
    filesBox = shelf
    let lead = shelf.map { CGFloat($0.height) + FilesView.inset } ?? 0
    var size = CGSize(width: max(box.size.width + pad.width * 2, style.space(44)), height: box.size.height + pad.height * 2)
    if let cut {
      // As wide as it can be, cut or not: the words do not move sideways when it grows.
      size = CGSize(width: most, height: pad.height + (isOpen ? box.size.height : cut) + FoldButton.height(style))
    }
    if let shelf {
      size.width = max(size.width, CGFloat(shelf.width) + FilesView.inset * 2)
      size.height = parts.text.isEmpty ? lead + FilesView.inset : size.height + lead
    }
    bubble = CGRect(x: isTheirs ? gutter : width - gutter - size.width, y: y, width: size.width, height: size.height)
    y = bubble.maxY
    if noteText != nil { y += 6 + style.line(.small) }
    return y
  }

  /// The text as far as it is shown. Only its beginning is laid out to find out
  /// whether it is cut, and all of it only when somebody opens it.
  private func measured(_ width: CGFloat) -> TextBox {
    func box(_ text: String) -> TextBox {
      TextBox(Typeset.plain(text, .tight, colour: ink, style: style), width: width)
    }
    cut = nil
    let fold = Fold(lines: host.promptLines)
    guard fold.lines > 0 else { return box(parts.text) }
    // Letters are hardly ever narrower than a quarter of their size.
    var units = Int(CGFloat(fold.limit + 1) * max(width / (style.font(.tight).pointSize * 0.25), 20))
    while true {
      let (head, whole) = fold.head(parts.text, units: units)
      let made = box(head)
      let ends = made.layout.lineEnds
      if !whole, ends.count <= fold.limit { units *= 4; continue }
      guard fold.cuts(ends.count) else { return made }
      cut = ends[fold.lines - 1].rounded()
      if isOpen { return whole ? made : box(parts.text) }
      beginning = made.layout.beginning(until: cut!)
      return made
    }
  }

  override func estimate(_ width: CGFloat) -> CGFloat {
    let perLine = max(width * 0.7 / (style.font(.body).pointSize * 0.5), 8)
    var lines = (CGFloat(parts.text.utf8.count) / perLine).rounded(.up)
    if host.promptLines > 0, !isOpen { lines = min(lines, CGFloat(host.promptLines + 2)) }
    guard !files.isEmpty else { return lines * style.line(.body) + style.space(18) }
    let shelf = FilesBox(files, room: width * 0.7, card: FileTile.height(style)).height + 12
    return CGFloat(shelf) + (parts.text.isEmpty ? 0 : lines * style.line(.body) + style.space(18))
  }

  /// The bubble within the row.
  var bubbleFrame: CGRect { bubble }

  func shine() { bubbleView?.shine(style) }

  /// A second one, for the flight: its words begin in the colour of the field.
  func makeBubble() -> (view: BubbleView, before: TextCanvas) {
    let pad = MineRow.pad(style)
    let shown = box?.layout.text ?? NSAttributedString()
    func copy(_ colour: UIColor) -> TextBox {
      let text = NSMutableAttributedString(attributedString: shown)
      text.addAttribute(.foregroundColor, value: colour, range: NSRange(location: 0, length: text.length))
      return TextBox(text, width: bubble.width - pad.width * 2 + 1)
    }
    let view = BubbleView(copy(ink), style: style, size: bubble.size, folds: cut != nil, ground: ground, files: makeFiles())
    _ = view.files?.fill(host.pictures)
    if let cut {
      view.fold(at: isOpen ? nil : cut)
      view.add(FoldButton(style: style, words: words, ink: ink), open: isOpen)
    }
    let before = copy(style.palette.text).put(in: view.page, x: view.text.frame.minX, y: view.text.frame.minY)
    return (view, before)
  }

  private func makeFiles() -> FilesView? {
    filesBox.map { FilesView(files, box: $0, style: style, words: words, ink: ink) }
  }

  override func makeView() -> UIView {
    let made = UIView(frame: CGRect(x: 0, y: 0, width: width, height: height ?? 0))
    if let author { author.put(in: made, x: left(author.size.width, 6), y: 0) }
    let shelf = makeFiles()
    let bubbleView = BubbleView(box!, style: style, size: bubble.size, folds: cut != nil, ground: ground, files: shelf)
    for tile in shelf?.tiles ?? [] {
      tile.onTap = { [weak self, weak tile] in
        guard let tile else { return }
        self?.open(tile.file)
      }
    }
    bubbleView.frame = bubble
    bubbleView.isAccessibilityElement = true
    made.addSubview(bubbleView)
    addMenu(to: bubbleView)
    self.bubbleView = bubbleView
    fill()
    if let cut {
      bubbleView.fold(at: isOpen ? nil : cut)
      let strip = FoldButton(style: style, words: words, ink: ink)
      strip.onTap = { [weak self] in
        guard let self else { return }
        self.host.turn(self)
      }
      bubbleView.add(strip, open: isOpen)
    }
    speak()
    let label = UILabel()
    label.textAlignment = isTheirs ? .left : .right
    made.addSubview(label)
    note = label
    let tap = UITapGestureRecognizer(target: self, action: #selector(tapped(_:)))
    tap.cancelsTouchesInView = false
    made.addGestureRecognizer(tap)
    placeNote()
    return made
  }

  /// The part near the screen: a long message that is open is drawn only there.
  override func show(_ visible: CGRect) {
    guard !turning, let bubbleView else { return }
    bubbleView.show(visible.offsetBy(dx: -bubble.minX, dy: -bubble.minY))
  }

  // MARK: Cut or whole. First `begin`, then `place` within the movement, then `settle`.

  func begin(_ opens: Bool) {
    guard cut != nil else { return }
    let before = cut!
    isOpen = opens
    let old = box
    setHeight(layout(width))
    speak()
    guard let bubbleView, let box else { return }
    turning = !opens
    if opens {
      // The same lines at the same place, and those that were not there yet.
      bubbleView.take(box)
      bubbleView.fold(at: before)
    } else if let old {
      // The long text is seen until it is gone.
      bubbleView.fold(at: old.size.height)
    }
  }

  func place() {
    guard let bubbleView, cut != nil else { return }
    bubbleView.frame = bubble
    bubbleView.move(to: isOpen ? box?.size.height : cut, open: isOpen)
    placeNote()
  }

  func settle() {
    turning = false
    guard let bubbleView, let box, cut != nil else { return }
    bubbleView.take(box)
    bubbleView.fold(at: isOpen ? nil : cut)
  }

  private func placeNote() {
    guard let note else { return }
    note.frame = CGRect(x: isTheirs ? gutter + 6 : gutter, y: bubble.maxY + 6, width: width - gutter * 2 - 6, height: style.line(.small))
    note.attributedText = noteText?.1
    note.alpha = noteText == nil ? 0 : 1
  }

  private func showNote() {
    guard let note else { return }
    UIView.transition(with: note, duration: 0.2, options: [.transitionCrossDissolve, .allowUserInteraction]) { self.placeNote() }
  }

  @objc private func tapped(_ tap: UITapGestureRecognizer) {
    let hit = view?.hitTest(tap.location(in: view), with: nil)
    guard parts.state == .failed, !(hit is FoldButton), !(hit is FileTile) else { return }
    host.send("onRetry", ["id": item.id])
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

  /// From there to nothing, downwards: for a mask.
  func fade() {
    guard let gradient = layer as? CAGradientLayer else { return }
    gradient.colors = [UIColor.black.cgColor, UIColor.black.withAlphaComponent(0).cgColor]
    gradient.startPoint = CGPoint(x: 0.5, y: 0)
    gradient.endPoint = CGPoint(x: 0.5, y: 1)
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
  /// The text and what fades it out where it is cut.
  let page = UIView()
  private var box: TextBox
  private(set) var text: TextCanvas
  private(set) weak var button: FoldButton?
  let files: FilesView?
  /// What stands above the text.
  private let lead: CGFloat
  private let pad: CGSize
  private let line: CGFloat
  private let folds: Bool
  private var shade: Shade?
  /// Of VoiceOver's double tap; without it the tap is a tap.
  var onActivate: (() -> Bool)?

  init(_ box: TextBox, style: Style, size: CGSize, folds: Bool, ground colours: [UIColor], files: FilesView? = nil) {
    self.box = box
    self.files = files
    lead = files?.frame.maxY ?? 0
    self.folds = folds
    pad = MineRow.pad(style)
    line = style.line(.tight)
    let x = folds || files != nil ? pad.width : ((size.width - box.size.width) / 2).rounded()
    // Of a very long one only the beginning; the rest comes with `show`.
    text = box.put(in: page, x: x, y: lead + pad.height, visible: CGRect(x: 0, y: 0, width: box.size.width, height: min(box.size.height, 1200)))
    super.init(frame: CGRect(origin: .zero, size: size))
    ground.frame = bounds
    ground.autoresizingMask = [.flexibleWidth, .flexibleHeight]
    ground.fill(colours)
    ground.layer.cornerRadius = min(style.radius.bubble, size.height / 2)
    ground.layer.cornerCurve = .continuous
    ground.clipsToBounds = true
    addSubview(ground)
    if let files { addSubview(files) }
    // The text stands on the bubble, not in it: in flight the two move apart.
    page.frame = bounds
    page.isUserInteractionEnabled = false
    addSubview(page)
  }

  required init?(coder: NSCoder) { nil }

  override func accessibilityActivate() -> Bool { onActivate?() ?? false }

  func show(_ visible: CGRect) { text.show(visible.offsetBy(dx: -text.frame.minX, dy: -text.frame.minY)) }

  /// Another layout of the same text: its lines stand where they stood.
  func take(_ new: TextBox) {
    guard new !== box else { return }
    let old = text
    box = new
    text = new.put(in: page, x: old.frame.minX, y: old.frame.minY, visible: CGRect(x: 0, y: 0, width: new.size.width, height: min(new.size.height, 1200)))
    old.removeFromSuperview()
  }

  func add(_ button: FoldButton, open: Bool) {
    self.button = button
    addSubview(button)
    button.frame = strip
    button.set(open: open)
  }

  private var strip: CGRect {
    let height = button?.wanted ?? 44
    return CGRect(x: 0, y: bounds.height - height, width: bounds.width, height: height)
  }

  /// The text ends there and fades out before it; nil shows all of it.
  func fold(at end: CGFloat?) {
    guard let end else {
      page.mask = nil
      shade = nil
      page.frame = bounds
      page.clipsToBounds = false
      return
    }
    let shade = self.shade ?? Shade(fade: (line * 2.5).rounded())
    self.shade = shade
    page.clipsToBounds = true
    page.frame = CGRect(x: 0, y: 0, width: bounds.width, height: lead + pad.height + end)
    shade.frame = CGRect(x: 0, y: 0, width: bounds.width, height: min(lead + pad.height + end, 4000) + (end >= box.size.height ? shade.fade : 0))
    shade.place()
    page.mask = shade
  }

  /// Within a movement. The shade goes no further than anybody can see.
  func move(to end: CGFloat?, open: Bool) {
    guard let end else { return }
    let height = lead + pad.height + end
    page.frame = CGRect(x: 0, y: 0, width: bounds.width, height: height)
    if let shade {
      shade.frame = CGRect(x: 0, y: 0, width: bounds.width, height: min(height, 4000) + (open ? shade.fade : 0))
      shade.place()
    }
    button?.frame = strip
    button?.set(open: open)
  }
}

/// What lets the last lines of a cut text fade out. The words themselves become
/// clear, so it is always the bubble's own colour that is seen, whichever it is.
@MainActor
private final class Shade: UIView {
  let fade: CGFloat
  private let full = UIView()
  private let end = Ground()

  init(fade: CGFloat) {
    self.fade = fade
    super.init(frame: .zero)
    full.backgroundColor = .black
    end.fade()
    addSubview(full)
    addSubview(end)
  }

  required init?(coder: NSCoder) { nil }

  func place() {
    full.frame = CGRect(x: 0, y: 0, width: bounds.width, height: max(bounds.height - fade, 0))
    end.frame = CGRect(x: 0, y: bounds.height - fade, width: bounds.width, height: fade)
  }
}

/// "Show all" at the foot of a message that is cut, as wide as the bubble.
@MainActor
final class FoldButton: PressControl {
  private let label = UILabel()
  private let arrow = UIImageView()
  private let words: (more: String, less: String)
  let wanted: CGFloat
  private let inset: CGFloat

  /// A whole finger, or more with large letters.
  static func height(_ style: Style) -> CGFloat { max(44, style.line(.small) + 22) }

  init(style: Style, words: JSON, ink: UIColor) {
    self.words = (Reader.string(words["showAll"]), Reader.string(words["showLess"]))
    wanted = FoldButton.height(style)
    inset = MineRow.pad(style).width
    super.init(frame: .zero)
    // The bubble is one thing to VoiceOver; its double tap does the same.
    isAccessibilityElement = false
    pressScale = 1
    label.font = style.font(.medium).withSize(style.font(.small).pointSize)
    label.textColor = ink
    arrow.contentMode = .center
    arrow.tintColor = ink
    arrow.image = UIImage(
      systemName: "chevron.down",
      withConfiguration: UIImage.SymbolConfiguration(pointSize: style.font(.small).pointSize * 0.75, weight: .semibold))
    addSubview(label)
    addSubview(arrow)
  }

  required init?(coder: NSCoder) { nil }

  func set(open: Bool) {
    let text = open ? words.less : words.more
    let side = wanted / 2
    // The words change at once; only places and the arrow move.
    UIView.performWithoutAnimation {
      label.text = text
      let width = min(label.sizeThatFits(CGSize(width: 1000, height: wanted)).width.rounded(.up), max(bounds.width - inset * 2 - side, 0))
      label.frame = CGRect(x: inset, y: 0, width: width, height: wanted)
      arrow.bounds = CGRect(x: 0, y: 0, width: side, height: side)
      arrow.center = CGPoint(x: label.frame.maxX + 3 + side / 2, y: wanted / 2)
    }
    arrow.transform = open ? CGAffineTransform(rotationAngle: .pi) : .identity
  }
}
