import UIKit

/// One block of an answer: it knows its size without a view and makes the view
/// only when it comes near the screen.
@MainActor
class Piece {
  private(set) var block: Block
  let style: Style
  var width: CGFloat
  var height: CGFloat = 0
  /// The colour of the text, where it is not the page's own.
  let colour: UIColor?

  init(_ block: Block, style: Style, width: CGFloat, colour: UIColor?) {
    self.block = block
    self.style = style
    self.width = width
    self.colour = colour
  }

  static func make(_ block: Block, style: Style, width: CGFloat, colour: UIColor? = nil, words: JSON, birth: CFTimeInterval? = nil) -> Piece {
    let piece: Piece
    switch block {
    case .heading, .text, .list: piece = TextPiece(block, style: style, width: width, colour: colour)
    case .code: piece = CodePiece(block, style: style, width: width, words: words)
    case .quote: piece = QuotePiece(block, style: style, width: width, words: words)
    case .table: piece = TablePiece(block, style: style, width: width, colour: colour)
    case .rule: piece = RulePiece(block, style: style, width: width, colour: colour)
    }
    piece.set(block, birth: birth)
    return piece
  }

  /// Takes the block in its new state and measures it.
  final func set(_ block: Block, birth: CFTimeInterval?) {
    self.block = block
    update(birth: birth)
  }

  func update(birth: CFTimeInterval?) {}
  func makeView() -> UIView { UIView() }
  /// The part of it that is near the screen, in its own coordinates.
  func show(_ visible: CGRect) {}
  func drop() {}
  /// Draws one frame of what is fading in. False when there is nothing left.
  func tick(_ now: CFTimeInterval) -> Bool { false }
  func settle() {}
  func target(at point: CGPoint) -> Target? { nil }
  var targets: [(url: String, title: String)] { [] }

  /// Room above it, given what stands there.
  func gap(after previous: Block?) -> CGFloat {
    guard let previous else { return 0 }
    let base = style.space(style.blockGap)
    if case .heading = block { return base * 2 }
    if case .heading = previous { return (base * 0.6).rounded() }
    switch (previous, block) {
    case (.rule, _), (_, .rule): return (base * 1.6).rounded()
    default: return base
    }
  }
}

struct Target {
  var url: String
  var highlight: @MainActor (Bool) -> Void
}

// MARK: - Text

@MainActor
final class TextPiece: Piece {
  private var layout: TextLayout?
  private weak var canvas: TextCanvas?

  private func typeset() -> NSAttributedString {
    switch block {
    case .heading(let level, let spans):
      return Typeset.spans(spans, role: level <= 1 ? .title1 : level == 2 ? .title2 : .title3, colour: colour, style: style, width: width)
    case .text(let spans): return Typeset.spans(spans, role: .body, colour: colour, style: style, width: width)
    case .list(let items): return Typeset.list(items, style: style, width: width, colour: colour)
    default: return NSAttributedString()
    }
  }

  override func update(birth: CFTimeInterval?) {
    let text = typeset()
    if let layout {
      layout.setWidth(width)
      let dirty = layout.grow(to: text, birth: birth)
      canvas?.frame.size = CGSize(width: width, height: layout.size.height)
      if let dirty { canvas?.redraw(dirty) }
    } else if birth != nil {
      let fresh = TextLayout(NSAttributedString(), width: width)
      fresh.arrival = style.palette.accent
      _ = fresh.grow(to: text, birth: birth)
      layout = fresh
    } else {
      layout = TextLayout(text, width: width)
    }
    height = layout?.size.height ?? 0
  }

  override func makeView() -> UIView {
    let view = TextCanvas(layout!)
    view.frame.size.width = width
    canvas = view
    return view
  }

  override func show(_ visible: CGRect) { canvas?.show(visible) }

  override func tick(_ now: CFTimeInterval) -> Bool {
    guard let layout, layout.isFading else { return false }
    if let area = layout.fadingArea(at: now) { canvas?.redraw(area) }
    return layout.isFading
  }

  override func settle() {
    layout?.settle()
    canvas?.redraw()
  }

  override func target(at point: CGPoint) -> Target? {
    guard let hit = layout?.target(at: point) else { return nil }
    let colour = style.palette.accent.withAlphaComponent(0.16)
    return Target(url: hit.url) { [weak canvas] on in canvas?.highlight(on ? hit.range : nil, colour: colour) }
  }

  override var targets: [(url: String, title: String)] {
    guard let layout else { return [] }
    return layout.targets.map { target in
      var title = (layout.text.string as NSString).substring(with: target.range)
      if let chip = layout.text.attribute(.attachment, at: target.range.location, effectiveRange: nil) as? ChipAttachment {
        title = chip.accessibilityLabel ?? title
      }
      return (target.url, title)
    }
  }
}

// MARK: - Code

/// Lines are never broken: the block scrolls by itself.
@MainActor
final class CodePiece: Piece {
  private var layout: TextLayout?
  private weak var view: CodeView?
  private let words: JSON

  init(_ block: Block, style: Style, width: CGFloat, words: JSON) {
    self.words = words
    super.init(block, style: style, width: width, colour: nil)
  }

  private var pad: CGFloat { 16 }
  private var head: CGFloat { max(style.line(.small) + 16, 40) }

  override func update(birth: CFTimeInterval?) {
    guard case .code(let language, let text) = block else { return }
    var shown = text
    while shown.hasSuffix("\n") { shown.removeLast() }
    let set = NSAttributedString(string: shown, attributes: style.attributes(.code))
    if let layout {
      if let dirty = layout.grow(to: set, birth: birth) { view?.canvas.redraw(dirty) }
    } else {
      layout = TextLayout(birth == nil ? set : NSAttributedString(), width: 6000)
      layout?.arrival = style.palette.accent
      if birth != nil { _ = layout?.grow(to: set, birth: birth) }
    }
    let size = layout!.size
    height = head + size.height + pad
    view?.set(size: size, language: language, text: text)
  }

  override func makeView() -> UIView {
    guard case .code(let language, let text) = block, let layout else { return UIView() }
    let made = CodeView(layout, style: style, words: words, head: head, pad: pad)
    made.frame = CGRect(x: 0, y: 0, width: width, height: height)
    made.set(size: layout.size, language: language, text: text)
    view = made
    return made
  }

  override func show(_ visible: CGRect) { view?.show(visible) }

  override func tick(_ now: CFTimeInterval) -> Bool {
    guard let layout, layout.isFading else { return false }
    if let area = layout.fadingArea(at: now) { view?.canvas.redraw(area) }
    return layout.isFading
  }

  override func settle() {
    layout?.settle()
    view?.canvas.redraw()
  }
}

@MainActor
final class CodeView: UIView, UIScrollViewDelegate {
  let canvas: TextCanvas
  private let frameOfCode = UIView()
  private let scroll = UIScrollView()
  private let label = UILabel()
  private let copy: CopyButton
  private let head: CGFloat
  private let pad: CGFloat
  private var seen = CGRect.zero
  private let edge = CAGradientLayer()

  init(_ layout: TextLayout, style: Style, words: JSON, head: CGFloat, pad: CGFloat) {
    canvas = TextCanvas(layout)
    self.head = head
    self.pad = pad
    copy = CopyButton(style: style, words: words)
    super.init(frame: .zero)
    backgroundColor = style.palette.surface
    layer.cornerRadius = style.radius.code
    layer.cornerCurve = .continuous
    clipsToBounds = true
    label.font = style.font(.small)
    label.textColor = style.palette.muted
    scroll.showsHorizontalScrollIndicator = false
    scroll.alwaysBounceHorizontal = false
    scroll.contentInsetAdjustmentBehavior = .never
    scroll.scrollsToTop = false
    scroll.delegate = self
    edge.startPoint = CGPoint(x: 0, y: 0.5)
    edge.endPoint = CGPoint(x: 1, y: 0.5)
    frameOfCode.layer.mask = edge
    addSubview(frameOfCode)
    frameOfCode.addSubview(scroll)
    scroll.addSubview(canvas)
    addSubview(label)
    addSubview(copy)
  }

  required init?(coder: NSCoder) { nil }

  func set(size: CGSize, language: String?, text: String) {
    label.text = language
    copy.text = text
    canvas.frame = CGRect(x: pad, y: 0, width: size.width, height: size.height)
    scroll.contentSize = CGSize(width: size.width + pad * 2, height: size.height)
    setNeedsLayout()
    show(seen)
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    let button = copy.sizeThatFits(bounds.size)
    copy.frame = CGRect(x: bounds.width - button.width - 4, y: 0, width: button.width, height: head)
    label.frame = CGRect(x: pad, y: 0, width: max(copy.frame.minX - pad - 8, 0), height: head)
    frameOfCode.frame = CGRect(x: 0, y: head, width: bounds.width, height: max(bounds.height - head, 0))
    scroll.frame = frameOfCode.bounds
    fade()
  }

  func scrollViewDidScroll(_ scrollView: UIScrollView) { fade() }

  /// Lines that run out at the right fade there, so that one sees they go on.
  private func fade() {
    let more = scroll.contentSize.width - scroll.contentOffset.x - scroll.bounds.width
    let most = min(max(more / 24, 0), 1)
    CATransaction.begin()
    CATransaction.setDisableActions(true)
    edge.frame = frameOfCode.bounds
    edge.colors = [UIColor.black.cgColor, UIColor.black.cgColor, UIColor.black.withAlphaComponent(1 - most).cgColor]
    edge.locations = [0, NSNumber(value: Double(1 - 40 / max(bounds.width, 41))), 1]
    CATransaction.commit()
  }

  func show(_ visible: CGRect) {
    seen = visible
    canvas.show(CGRect(x: 0, y: visible.minY - head, width: canvas.bounds.width, height: visible.height))
  }
}

/// Copies and says so, for a moment, in its own place.
@MainActor
final class CopyButton: PressControl {
  var text = ""
  private let label = UILabel()
  private let words: JSON
  private var back: DispatchWorkItem?
  private let style: Style
  private var tick: Tick?

  init(style: Style, words: JSON) {
    self.words = words
    self.style = style
    super.init(frame: .zero)
    label.font = style.font(.small)
    label.textColor = style.palette.muted
    label.textAlignment = .right
    label.text = Reader.string(words["copy"])
    addSubview(label)
    accessibilityLabel = label.text
    onTap = { [weak self] in self?.copyNow() }
  }

  required init?(coder: NSCoder) { nil }

  override func sizeThatFits(_ size: CGSize) -> CGSize {
    CGSize(width: max(ceil(label.intrinsicContentSize.width) + 24, 44), height: 44)
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    label.frame = CGRect(x: 0, y: 0, width: bounds.width - 12, height: bounds.height)
  }

  /// Also for the screen reader, which copies without the button.
  static func copy(_ text: String, words: JSON) {
    UIPasteboard.general.string = text
    UIAccessibility.post(notification: .announcement, argument: Reader.string(words["copied"]))
  }

  private func copyNow() {
    CopyButton.copy(text, words: words)
    if tick == nil {
      let side = style.space(16)
      let made = Tick(side: side, colour: style.palette.done)
      made.center = CGPoint(x: label.frame.maxX - side / 2, y: bounds.midY)
      addSubview(made)
      tick = made
      let line = style.line(.small)
      Roll.out(label, height: line, style) {}
      Roll.in(made, height: line, style)
      made.draw(after: 0.08)
    }
    back?.cancel()
    let work = DispatchWorkItem { [weak self] in
      guard let self, let old = self.tick else { return }
      self.tick = nil
      let line = self.style.line(.small)
      Roll.out(old, height: line, self.style) { old.removeFromSuperview() }
      Roll.in(self.label, height: line, self.style)
    }
    back = work
    DispatchQueue.main.asyncAfter(deadline: .now() + 1.6, execute: work)
  }
}

// MARK: - Quote

@MainActor
final class QuotePiece: Piece {
  private var page: Page
  private weak var view: UIView?
  private weak var bar: UIView?

  init(_ block: Block, style: Style, width: CGFloat, words: JSON) {
    page = Page(style: style, width: width - 16, colour: style.palette.muted, words: words)
    super.init(block, style: style, width: width, colour: nil)
  }

  override func update(birth: CFTimeInterval?) {
    guard case .quote(let blocks) = block else { return }
    page.set(blocks, birth: birth)
    height = page.height
    bar?.frame = CGRect(x: 0, y: 2, width: 2, height: max(height - 4, 0))
  }

  override func makeView() -> UIView {
    let made = UIView(frame: CGRect(x: 0, y: 0, width: width, height: height))
    let line = UIView(frame: CGRect(x: 0, y: 2, width: 2, height: max(height - 4, 0)))
    line.backgroundColor = style.palette.line
    line.layer.cornerRadius = 1
    made.addSubview(line)
    page.attach(to: made, at: CGPoint(x: 16, y: 0))
    view = made
    bar = line
    return made
  }

  override func show(_ visible: CGRect) { page.show(visible.offsetBy(dx: -16, dy: 0)) }
  override func drop() { page.detach() }
  override func tick(_ now: CFTimeInterval) -> Bool { page.tick(now) }
  override func settle() { page.settle() }
  override func target(at point: CGPoint) -> Target? { page.target(at: CGPoint(x: point.x - 16, y: point.y)) }
  override var targets: [(url: String, title: String)] { page.targets }
}

// MARK: - Table

/// As wide as its content wants, within reason; wider than the page it scrolls
/// by itself, up to the edges of the screen.
@MainActor
final class TablePiece: Piece {
  private var cells: [[TextLayout]] = []
  private var texts: [[[Span]]] = []
  private var columns: [CGFloat] = []
  private var rowHeights: [CGFloat] = []
  private weak var view: TableView?

  /// Room between two columns; the last one has none.
  private var between: CGFloat { 20 }
  private var padY: CGFloat { style.space(10) }

  override func update(birth: CFTimeInterval?) {
    guard case .table(_, let head, let rows) = block else { return }
    let all = (head.isEmpty ? [] : [head]) + rows
    if all == texts { return }
    let old = cells.count
    texts = all
    let count = all.map(\.count).max() ?? 0
    let widest = min(width * 0.75, 288 * style.space(100) / 100)
    cells = all.enumerated().map { index, row in
      row.map { spans in
        let text = Typeset.spans(spans, role: index == 0 && !head.isEmpty ? .small : .tight, colour: index == 0 && !head.isEmpty ? style.palette.muted : colour, style: style, width: widest)
        return TextLayout(text, width: widest)
      }
    }
    columns = (0..<count).map { c in cells.compactMap { c < $0.count ? $0[c].size.width : nil }.max() ?? 0 }
    // A table that is a little narrower than the page fills it.
    let natural = columns.reduce(0, +) + between * CGFloat(max(count - 1, 0))
    if natural < width, count > 0 {
      let extra = (width - natural) / CGFloat(count)
      columns = columns.map { $0 + extra }
    }
    rowHeights = cells.enumerated().map { index, row in
      let text = row.map(\.size.height).max() ?? style.line(.tight)
      return index == 0 && !head.isEmpty ? text + style.space(8) : text + padY * 2
    }
    height = rowHeights.reduce(0, +)
    if let view { fill(view, fresh: birth == nil ? nil : old) }
  }

  private func fill(_ view: TableView, fresh: Int?) {
    guard case .table(let align, let head, _) = block else { return }
    view.set(
      cells: cells, columns: columns, heights: rowHeights, align: align, hasHead: !head.isEmpty, between: between, padY: padY, fresh: fresh)
  }

  override func makeView() -> UIView {
    let made = TableView(style: style)
    made.frame = CGRect(x: 0, y: 0, width: width, height: height)
    fill(made, fresh: nil)
    view = made
    return made
  }

  override func target(at point: CGPoint) -> Target? { view?.target(at: point) }

  override var targets: [(url: String, title: String)] {
    cells.flatMap { $0.flatMap { layout in layout.targets.map { ($0.url, (layout.text.string as NSString).substring(with: $0.range)) } } }
  }
}

@MainActor
final class TableView: UIView {
  private let style: Style
  private let scroll = UIScrollView()
  private let content = UIView()
  private var canvases: [TextCanvas] = []
  private var placed = false

  init(style: Style) {
    self.style = style
    super.init(frame: .zero)
    scroll.showsHorizontalScrollIndicator = false
    scroll.contentInsetAdjustmentBehavior = .never
    scroll.scrollsToTop = false
    addSubview(scroll)
    scroll.addSubview(content)
  }

  required init?(coder: NSCoder) { nil }

  override func layoutSubviews() {
    super.layoutSubviews()
    // Out over the margins, so that a wide table runs off the screen and does
    // not end at an edge that nobody sees.
    scroll.frame = bounds.insetBy(dx: -style.gutter, dy: 0)
    // On a wide screen it grows out to both sides before it scrolls.
    let side = style.gutter - min(max((content.frame.width - bounds.width) / 2, 0), style.spare)
    scroll.contentInset = UIEdgeInsets(top: 0, left: side, bottom: 0, right: side)
    if !placed { scroll.contentOffset.x = -side; placed = bounds.width > 0 }
  }

  /// What stands out over the text can be touched too.
  override func point(inside point: CGPoint, with event: UIEvent?) -> Bool { bounds.insetBy(dx: -style.spare, dy: 0).contains(point) }

  func set(cells: [[TextLayout]], columns: [CGFloat], heights: [CGFloat], align: [String], hasHead: Bool, between: CGFloat, padY: CGFloat, fresh: Int?) {
    canvases.forEach { $0.superview?.removeFromSuperview() }
    canvases = []
    let total = columns.reduce(0, +) + between * CGFloat(max(columns.count - 1, 0))
    let before = content.frame.width
    var y: CGFloat = 0
    for (r, row) in cells.enumerated() {
      let line = UIView(frame: CGRect(x: 0, y: y, width: total, height: heights[r]))
      if r > 0 {
        let rule = UIView(frame: CGRect(x: 0, y: 0, width: total, height: 1 / UIScreen.main.scale))
        rule.backgroundColor = style.palette.line
        line.addSubview(rule)
      }
      var x: CGFloat = 0
      for (c, layout) in row.enumerated() {
        let canvas = TextCanvas(layout)
        let free = columns[c] - layout.size.width
        let side = c < align.count ? align[c] : "left"
        let shift = side == "right" ? free : side == "center" ? (free / 2).rounded() : 0
        canvas.frame = CGRect(x: x + shift, y: r == 0 && hasHead ? 0 : padY, width: layout.size.width, height: layout.size.height)
        canvas.show(canvas.bounds)
        line.addSubview(canvas)
        canvases.append(canvas)
        x += columns[c] + between
      }
      content.addSubview(line)
      if let fresh, r >= fresh {
        line.alpha = 0
        UIView.animate(withDuration: 0.28, delay: 0, options: [.curveEaseOut, .allowUserInteraction]) { line.alpha = 1 }
      }
      y += heights[r]
    }
    content.frame = CGRect(x: 0, y: 0, width: total, height: y)
    scroll.contentSize = content.frame.size
    scroll.isScrollEnabled = total > frame.width + style.spare * 2 + 1
    if placed, style.spare > 0, total != before { placed = false; setNeedsLayout() }
  }

  func target(at point: CGPoint) -> Target? {
    for canvas in canvases {
      let p = canvas.convert(point, from: self)
      if let hit = canvas.layout.target(at: p) {
        let colour = style.palette.accent.withAlphaComponent(0.16)
        return Target(url: hit.url) { [weak canvas] on in canvas?.highlight(on ? hit.range : nil, colour: colour) }
      }
    }
    return nil
  }
}

// MARK: - Rule

@MainActor
final class RulePiece: Piece {
  override func update(birth: CFTimeInterval?) { height = 1 }

  override func makeView() -> UIView {
    let made = UIView(frame: CGRect(x: 0, y: 0, width: width, height: 1))
    made.backgroundColor = style.palette.line
    return made
  }
}
