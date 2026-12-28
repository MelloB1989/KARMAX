import UIKit

/// The scrolling page. Rows are measured before they are seen and never after,
/// so nothing moves under the finger: a row far above whose height was only
/// guessed is measured in quiet moments, and the offset is moved by the
/// difference in the same step.
@MainActor
final class ListView: UIScrollView {
  private(set) var rows: [Row] = []
  private var tops: [CGFloat] = []
  private var end: CGFloat = 0
  /// Room below the last row, for the figure.
  var tail: CGFloat = 0 { didSet { if tail != oldValue { sizeContent() } } }
  private var unmeasured = true

  /// Whether the end stays in view while the content grows.
  var pinned = true
  /// Moves the views that stand after the rows. `shift` is how far the whole end
  /// moved because something above it was measured or came in: what stands
  /// there goes along at once, and only the rest is a movement.
  var onArrange: ((_ shift: CGFloat) -> Void)?

  override init(frame: CGRect) {
    super.init(frame: frame)
    contentInsetAdjustmentBehavior = .never
    alwaysBounceVertical = true
    keyboardDismissMode = .interactive
    delaysContentTouches = false
    // A mouse that is dragged marks words; its wheel, a trackpad and a finger scroll.
    panGestureRecognizer.allowedTouchTypes = [UITouch.TouchType.direct, .pencil].map { NSNumber(value: $0.rawValue) }
    showsHorizontalScrollIndicator = false
  }

  required init?(coder: NSCoder) { nil }

  override func touchesShouldCancel(in view: UIView) -> Bool { true }

  // MARK: Where things are

  private var width: CGFloat { bounds.width }
  private var topOffset: CGFloat { -contentInset.top }
  var endOffset: CGFloat { max(contentSize.height + contentInset.bottom - bounds.height, topOffset) }
  var distanceToEnd: CGFloat { endOffset - contentOffset.y }
  var contentEnd: CGFloat { end }

  func frame(of row: Row) -> CGRect? {
    guard let index = rows.firstIndex(where: { $0 === row }) else { return nil }
    return CGRect(x: 0, y: tops[index], width: width, height: height(index))
  }

  private func height(_ index: Int) -> CGFloat { rows[index].height ?? rows[index].guess(width) }

  // MARK: Changes

  /// Sets the rows. Those that stay keep their place on the screen, unless the
  /// list is pinned to its end.
  func set(_ new: [Row]) {
    let anchor = self.anchor()
    let staying = Set(new.map(ObjectIdentifier.init))
    let last = rows.lastIndex { staying.contains(ObjectIdentifier($0)) }.map { (rows[$0], tops[$0]) }
    for row in rows where !staying.contains(ObjectIdentifier(row)) { row.drop() }
    let had = Set(rows.map(ObjectIdentifier.init))
    rows = new
    unmeasured = true
    // What is new at the end is measured at once: the page then grows by just
    // that, and the end can glide there.
    if width > 0 {
      for row in new.suffix(4) where row.height == nil && !had.contains(ObjectIdentifier(row)) { _ = row.measure(width) }
    }
    let shift = arrange(keeping: last)
    if pinned { if abs(shift) > 0.01 { bounds.origin.y += shift } } else { hold(anchor) }
    fill()
  }

  /// A row that is on the screen and where it stands.
  private func anchor() -> (Row, CGFloat)? {
    guard !pinned else { return nil }
    let line = contentOffset.y + contentInset.top
    guard let index = rows.indices.first(where: { tops[$0] + height($0) > line }) else { return nil }
    return (rows[index], tops[index] - contentOffset.y)
  }

  private func hold(_ anchor: (Row, CGFloat)?) {
    guard let (row, place) = anchor, let index = rows.firstIndex(where: { $0 === row }) else { return }
    let wanted = tops[index] - place
    // Through the bounds: setting the offset would end a running deceleration.
    if abs(wanted - bounds.origin.y) > 0.01 { bounds.origin.y = wanted }
  }

  /// `keeping` is a row and where it stood; `measured` says that nothing but
  /// guessed heights changed. Either tells how far the end was shifted.
  @discardableResult
  private func arrange(from first: Int = 0, keeping: (row: Row, top: CGFloat)? = nil, measured: Bool = false) -> CGFloat {
    let before = end
    if tops.count != rows.count { tops = Array(repeating: 0, count: rows.count) }
    var y = first > 0 ? tops[first - 1] + height(first - 1) : 0
    for index in first..<max(rows.count, first) {
      y += rows[index].gap(after: index > 0 ? rows[index - 1] : nil)
      tops[index] = y
      y += height(index)
      place(index)
    }
    end = y
    sizeContent()
    var shift = measured ? end - before : 0
    if let keeping, let index = rows.firstIndex(where: { $0 === keeping.row }) { shift = tops[index] - keeping.top }
    onArrange?(shift)
    return shift
  }

  private func place(_ index: Int) {
    guard let view = rows[index].view else { return }
    let frame = CGRect(x: 0, y: tops[index], width: width, height: height(index))
    if view.frame != frame { view.frame = frame }
  }

  private func sizeContent() {
    let size = CGSize(width: width, height: end + tail)
    if contentSize != size { contentSize = size }
  }

  /// Measures what is near the screen, makes the views there, drops the others.
  func fill() {
    guard width > 0, !filling else { return }
    filling = true
    defer { filling = false }
    for _ in 0..<12 {
      let area = near
      guard let first = rows.indices.first(where: { rows[$0].height == nil && tops[$0] < area.maxY && tops[$0] + height($0) > area.minY })
      else { break }
      let anchor = self.anchor(), gap = distanceToEnd
      for index in first..<rows.count where tops[index] < area.maxY && rows[index].height == nil { _ = rows[index].measure(width) }
      arrange(from: first, measured: true)
      hold(anchor)
      if pinned { bounds.origin.y = endOffset - gap }
    }
    let area = near
    for (index, row) in rows.enumerated() {
      let frame = CGRect(x: 0, y: tops[index], width: width, height: height(index))
      if row.height != nil, frame.minY < area.maxY, frame.maxY > area.minY {
        if row.view == nil {
          UIView.performWithoutAnimation {
            let view = row.makeViewIfNeeded()
            view.frame = frame
            insertSubview(view, at: 0)
            view.layoutIfNeeded()
          }
        }
        row.show(area.offsetBy(dx: 0, dy: -frame.minY))
      } else if row.view != nil, !keeps {
        row.drop()
      }
    }
  }

  private var filling = false
  /// While a row grows, those it pushes off the screen are still seen going.
  var keeps = false { didSet { if oldValue, !keeps { fill() } } }

  /// A row that has been measured has another height, and the page goes to `offset`.
  func changed(_ row: Row, offset: () -> CGFloat) {
    guard let index = rows.firstIndex(where: { $0 === row }) else { return }
    arrange(from: index)
    let wanted = offset()
    if abs(wanted - contentOffset.y) > 0.01 { contentOffset.y = wanted }
    fill()
  }

  private var near: CGRect { CGRect(x: 0, y: bounds.minY - 500, width: width, height: bounds.height + 1000) }

  /// Uses a quiet moment to measure rows that were only guessed. False when
  /// all are known.
  func measureSome(until deadline: CFTimeInterval) -> Bool {
    guard unmeasured, width > 0, !isTracking, !isDecelerating else { return unmeasured && width > 0 }
    let anchor = self.anchor()
    let gap = distanceToEnd
    var lowest: Int?
    for index in rows.indices.reversed() where rows[index].height == nil {
      _ = rows[index].measure(width)
      lowest = index
      if CACurrentMediaTime() > deadline { break }
    }
    guard let lowest else { unmeasured = false; return false }
    arrange(from: lowest, measured: true)
    if pinned { bounds.origin.y = endOffset - gap } else { hold(anchor) }
    fill()
    return true
  }

  /// One row has another height.
  func changed(_ row: Row, animated: Bool) {
    guard let index = rows.firstIndex(where: { $0 === row }) else { return }
    let anchor = tops[index] + height(index) < contentOffset.y ? self.anchor() : nil
    if row.height == nil { _ = row.measure(width) }
    arrange(from: index)
    hold(anchor)
    fill()
  }

  /// What stands at the top of the window, to be asked before the width changes. While a window is
  /// dragged it stays the same: else each step would round it once more.
  func reading() -> Reading? {
    guard !pinned else { return nil }
    if let kept, abs(contentOffset.y - kept.offset) < 0.5, rows.contains(where: { $0 === kept.row }) { return kept }
    let line = contentOffset.y + contentInset.top
    guard let index = rows.indices.first(where: { tops[$0] + height($0) > line }) else { return nil }
    let held = Held(line: Double(line - tops[index]), tops: rows[index].partTops, height: Double(height(index)))
    return Reading(row: rows[index], held: held, offset: contentOffset.y)
  }

  struct Reading {
    let row: Row
    let held: Held
    var offset: CGFloat
  }

  private var kept: Reading?

  /// All rows have another width, and the same words stand at the top again.
  func rewiden(_ reading: Reading?) {
    unmeasured = true
    guard var reading, !pinned, let index = rows.firstIndex(where: { $0 === reading.row }) else { return remeasure() }
    // From there on, so that the page is long enough to go there.
    var room = bounds.height
    for next in index..<rows.count where room > 0 || next == index {
      let height = rows[next].measure(width)
      if next > index { room -= height }
    }
    arrange(measured: true)
    let line = reading.held.line(tops: reading.row.partTops, height: Double(height(index)))
    bounds.origin.y = min(max(tops[index] + CGFloat(line) - contentInset.top, topOffset), endOffset)
    fill()
    reading.offset = contentOffset.y
    kept = reading
  }

  func row(at point: CGPoint) -> Row? {
    rows.indices.first { tops[$0] <= point.y && tops[$0] + height($0) > point.y }.map { rows[$0] }
  }

  func remeasure() {
    let anchor = self.anchor()
    unmeasured = true
    arrange(measured: true)
    hold(anchor)
    if pinned { bounds.origin.y = endOffset }
    fill()
  }
}
