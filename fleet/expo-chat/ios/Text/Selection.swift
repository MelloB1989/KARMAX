import UIKit

/// Words that are marked with a mouse or a trackpad, within one message. A finger marks nothing: it scrolls,
/// and a long press opens the menu.
@MainActor
final class Selection {
  private struct Place {
    weak var canvas: TextCanvas?
    var index: Int
  }

  private(set) weak var row: Row?
  /// What is marked. It is still known when the page has scrolled away and its views are gone.
  private(set) var text = ""
  private var start: Place?
  private var marked: [Marked] = []

  private struct Marked {
    weak var canvas: TextCanvas?
  }

  /// The canvases of a message in the order one reads them, without those of its buttons.
  private func canvases(_ view: UIView) -> [TextCanvas] {
    var found: [(TextCanvas, CGRect)] = []
    func look(_ one: UIView) {
      if one is UIControl || one.isHidden { return }
      if let canvas = one as? TextCanvas { return found.append((canvas, canvas.convert(canvas.bounds, to: view))) }
      one.subviews.forEach(look)
    }
    look(view)
    // Cells of a table stand beside each other.
    return found.sorted { abs($0.1.minY - $1.1.minY) > 2 ? $0.1.minY < $1.1.minY : $0.1.minX < $1.1.minX }.map(\.0)
  }

  private func place(_ point: CGPoint, in view: UIView, among all: [TextCanvas]) -> Place? {
    let near = all.min { far($0, point, view) < far($1, point, view) }
    return near.map { Place(canvas: $0, index: $0.layout.index(at: $0.convert(point, from: view))) }
  }

  private func far(_ canvas: TextCanvas, _ point: CGPoint, _ view: UIView) -> CGFloat {
    let box = canvas.convert(canvas.bounds, to: view)
    let dy = max(box.minY - point.y, point.y - box.maxY, 0), dx = max(box.minX - point.x, point.x - box.maxX, 0)
    return dy * 1000 + dx
  }

  /// `point` in the view of the row. False: there are no words.
  func begin(_ row: Row, at point: CGPoint) -> Bool {
    clear()
    guard let view = row.view else { return false }
    start = place(point, in: view, among: canvases(view))
    self.row = start == nil ? nil : row
    return start != nil
  }

  func drag(to point: CGPoint, colour: UIColor) {
    guard let view = row?.view, let start, let from = start.canvas else { return }
    let all = canvases(view)
    guard let end = place(point, in: view, among: all), let to = end.canvas,
      let a = all.firstIndex(where: { $0 === from }), let b = all.firstIndex(where: { $0 === to })
    else { return }
    let forward = a < b || (a == b && start.index <= end.index)
    let (first, last) = forward ? ((a, start.index), (b, end.index)) : ((b, end.index), (a, start.index))
    mark(all, view, from: first, to: last, colour: colour)
  }

  func word(_ row: Row, at point: CGPoint, colour: UIColor) {
    guard begin(row, at: point), let view = row.view, let start, let canvas = start.canvas else { return }
    let all = canvases(view)
    guard let at = all.firstIndex(where: { $0 === canvas }) else { return }
    let word = canvas.layout.word(at: start.index)
    mark(all, view, from: (at, word.location), to: (at, NSMaxRange(word)), colour: colour)
  }

  private func mark(_ all: [TextCanvas], _ view: UIView, from: (Int, Int), to: (Int, Int), colour: UIColor) {
    marked.forEach { $0.canvas?.mark(nil, colour: colour) }
    marked = []
    text = ""
    var before: CGFloat?
    for at in from.0...to.0 {
      let canvas = all[at]
      let begin = at == from.0 ? from.1 : 0
      let end = at == to.0 ? to.1 : canvas.layout.text.length
      let range = NSRange(location: begin, length: max(end - begin, 0))
      canvas.mark(range, colour: colour)
      marked.append(Marked(canvas: canvas))
      let top = canvas.convert(canvas.bounds, to: view).minY
      if let before { text += abs(top - before) <= 2 ? "\t" : "\n" }
      text += canvas.layout.words(in: range)
      before = top
    }
  }

  func clear() {
    marked.forEach { $0.canvas?.mark(nil, colour: .clear) }
    marked = []
    text = ""
    start = nil
    row = nil
  }
}
