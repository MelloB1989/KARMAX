import UIKit
import UIKit.UIGestureRecognizerSubclass

/// The answer: set like a page, over the full width, without a bubble.
@MainActor
final class AnswerRow: Row {
  private var page: Page?
  private var reveal: Reveal
  private(set) var isStreaming: Bool
  private var spoken = ""
  private var pressed: Target?

  init(_ item: Item, host: RowHost, live: Bool) {
    var blocks: [Block] = [], done = true, plain = ""
    if case .answer(let b, let d, let p) = item.content { (blocks, done, plain) = (b, d, p) }
    // What was there when the chat opened stands there; what comes now, comes.
    reveal = Reveal(blocks: live ? [] : blocks, done: done && !live, whole: true)
    if live { reveal.patch(from: 0, blocks: blocks, done: done) }
    isStreaming = live || !done
    spoken = plain
    super.init(item, host: host)
    if isStreaming { host.rowNeedsTicks() }
  }

  /// Words are here that are not on the page yet.
  var isWriting: Bool { reveal.hasMore }

  override var plain: String { isStreaming || spoken.isEmpty ? reveal.blocks.plain : spoken }

  override func changed(from old: Item) {
    // While it is being written the patches lead, not the item.
    guard case .answer(let blocks, let done, let plain) = item.content, done else { return }
    spoken = plain
    if blocks != reveal.blocks || !reveal.done {
      var same = 0
      while same < min(blocks.count, reveal.blocks.count), blocks[same] == reveal.blocks[same] { same += 1 }
      patch(from: same, blocks: Array(blocks[same...]), done: true)
    }
  }

  func patch(from: Int, blocks: [Block], done: Bool) {
    reveal.patch(from: from, blocks: blocks, done: done)
    // Blocks that are already shown may have been put right.
    if height != nil, from < reveal.index { redo(birth: nil) }
    if !done { isStreaming = true }
    if view == nil, height != nil {
      reveal.finish()
      redo(birth: nil)
    }
    host.rowNeedsTicks()
  }

  override func reset() { page = nil }
  override var partTops: [Double] { page.map { $0.tops.isEmpty ? [0] : $0.tops } ?? [0] }

  override func layout(_ width: CGFloat) -> CGFloat {
    let inner = width - gutter * 2
    if page == nil || page?.width != inner {
      let had = view
      page?.detach()
      let made = Page(style: style, width: inner, words: words)
      made.set(reveal.visible)
      page = made
      if let had { made.attach(to: had, at: CGPoint(x: gutter, y: 0)) }
    }
    return page!.height
  }

  override func estimate(_ width: CGFloat) -> CGFloat {
    let perLine = max((width - gutter * 2) / (style.font(.body).pointSize * 0.5), 10)
    let line = style.line(.body)
    return reveal.blocks.reduce(0) { $0 + (CGFloat($1.length) / perLine).rounded(.up) * line + style.blockGap }
  }

  override func makeView() -> UIView {
    let made = AnswerView(frame: CGRect(x: 0, y: 0, width: width, height: height ?? 0))
    made.row = self
    page?.attach(to: made, at: CGPoint(x: gutter, y: 0))
    addMenu(to: made)
    let tap = LinkTap(target: self, action: #selector(tapped(_:)))
    tap.hit = { [weak self] point in self?.press(at: point) ?? false }
    tap.release = { [weak self] in self?.letGo() }
    made.addGestureRecognizer(tap)
    return made
  }

  override func willDrop() { page?.detach() }
  override func show(_ visible: CGRect) { page?.show(visible.offsetBy(dx: -gutter, dy: 0)) }

  // MARK: Words coming out

  override func tick(_ now: CFTimeInterval, _ dt: CFTimeInterval) -> Bool {
    var busy = false
    if reveal.hasMore || (isStreaming && reveal.done) {
      let from = reveal.index
      // Without movement what is here fades in at once.
      let still = style.reduceMotion && reveal.hasMore
      if still { reveal.finish() }
      let words = still ? 1 : reveal.advance(dt)
      if words > 0 {
        host.wordsCame()
        redo(from: from, birth: now)
      } else if reveal.index != from {
        redo(from: from, birth: now)
      }
      busy = true
      if reveal.finished, isStreaming {
        isStreaming = false
        host.answerArrived(self)
      }
    }
    if page?.tick(now) == true { busy = true }
    return busy
  }

  private func redo(from: Int = 0, birth: CFTimeInterval?) {
    guard let page else { return }
    let before = page.height
    page.set(reveal.visible, from: from, birth: birth)
    if page.height != before || height != page.height {
      setHeight(page.height)
      host.rowChanged(self, animated: false)
    }
  }

  /// Everything at once: the app went away, or somebody does not want to wait.
  func finishNow() {
    guard !reveal.caughtUp else { return }
    reveal.finish()
    redo(birth: nil)
    page?.settle()
    host.rowNeedsTicks()
  }

  // MARK: Links

  private func press(at point: CGPoint) -> Bool {
    guard let target = page?.target(at: CGPoint(x: point.x - gutter, y: point.y)) else { return false }
    pressed = target
    target.highlight(true)
    return true
  }

  private func letGo() {
    pressed?.highlight(false)
    pressed = nil
  }

  @objc private func tapped(_ tap: LinkTap) {
    if let url = pressed?.url { host.send("onLink", ["url": url]) }
    letGo()
  }

  // MARK: Reading aloud

  fileprivate func elements(in view: UIView) -> [Any] {
    // Not each word: while it is being written there is one element that says so.
    if isStreaming {
      let element = UIAccessibilityElement(accessibilityContainer: view)
      element.accessibilityLabel = Reader.string(words["them"])
      element.accessibilityTraits = [.staticText, .updatesFrequently]
      element.accessibilityFrameInContainerSpace = view.bounds
      return [element]
    }
    guard let page else { return [] }
    return page.stops.enumerated().map { index, stop in
      let element = UIAccessibilityElement(accessibilityContainer: view)
      element.accessibilityLabel = (index == 0 ? Reader.string(words["them"]) + ": " : "") + stop.block.plain
      element.accessibilityTraits = .staticText
      if case .heading = stop.block { element.accessibilityTraits = .header }
      element.accessibilityFrameInContainerSpace = stop.frame.offsetBy(dx: gutter, dy: 0)
      element.accessibilityCustomActions = stop.links.map { link in
        UIAccessibilityCustomAction(name: link.title) { [weak self] _ in
          self?.host.send("onLink", ["url": link.url])
          return true
        }
      } + codes(in: stop.block).map { text in
        UIAccessibilityCustomAction(name: Reader.string(words["copy"])) { [weak self] _ in
          guard let self else { return false }
          CopyButton.copy(text, words: self.words)
          return true
        }
      }
      return element
    }
  }

  /// A quote is one stop, so the code within it is copied from there.
  private func codes(in block: Block) -> [String] {
    switch block {
    case .code(_, let text): return [text]
    case .quote(let blocks): return blocks.flatMap { codes(in: $0) }
    default: return []
    }
  }
}

@MainActor
private final class AnswerView: UIView {
  weak var row: AnswerRow?
  override var accessibilityElements: [Any]? {
    get { row?.elements(in: self) }
    set {}
  }
}

/// A tap anywhere on the page that takes nothing from what lies under the finger.
@MainActor
final class QuietTap: UITapGestureRecognizer {
  override func canPrevent(_ other: UIGestureRecognizer) -> Bool { false }
  override func canBePrevented(by other: UIGestureRecognizer) -> Bool { false }
}

/// A tap that begins only on a link, and shows at once that it was hit.
@MainActor
final class LinkTap: UIGestureRecognizer {
  var hit: ((CGPoint) -> Bool)?
  var release: (() -> Void)?
  private var start = CGPoint.zero

  override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent) {
    guard touches.count == 1, let point = touches.first?.location(in: view), hit?(point) == true else {
      state = .failed
      return
    }
    start = point
  }

  override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent) {
    guard let point = touches.first?.location(in: view) else { return }
    if hypot(point.x - start.x, point.y - start.y) > 10 {
      release?()
      state = .failed
    }
  }

  override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent) { state = .recognized }

  override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent) {
    release?()
    state = .cancelled
  }

  override func canPrevent(_ other: UIGestureRecognizer) -> Bool { false }
}
