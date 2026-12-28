import UIKit

/// Blocks set one below the other. It is told what the blocks are now and
/// touches only those that differ.
@MainActor
final class Page {
  private struct Place {
    var piece: Piece
    var top: CGFloat
    var view: UIView?
  }

  let style: Style
  let width: CGFloat
  private let colour: UIColor?
  private let words: JSON
  private var places: [Place] = []
  private(set) var height: CGFloat = 0
  private weak var host: UIView?
  private var origin = CGPoint.zero
  private var visible = CGRect.null
  /// Blocks that may have words fading in; the others are at rest.
  private var alive = Set<Int>()

  init(style: Style, width: CGFloat, colour: UIColor? = nil, words: JSON) {
    self.style = style
    self.width = width
    self.colour = colour
    self.words = words
  }

  var blocks: [Block] { places.map(\.piece.block) }
  var tops: [Double] { places.map { Double($0.top) } }

  /// `from`: the caller knows that nothing before it has changed.
  func set(_ blocks: [Block], from: Int = 0, birth: CFTimeInterval? = nil) {
    var changed = false
    for index in min(from, places.count)..<max(blocks.count, min(from, places.count)) {
      let block = blocks[index]
      if index < places.count {
        let piece = places[index].piece
        if piece.block == block { continue }
        changed = true
        if piece.block.sameKind(as: block) {
          piece.set(block, birth: birth)
        } else {
          // It turned out to be something else: replaced where it stands.
          remove(index)
          places[index] = Place(piece: make(block, birth: birth), top: places[index].top, view: nil)
        }
      } else {
        changed = true
        places.append(Place(piece: make(block, birth: birth), top: 0, view: nil))
      }
      if birth != nil { alive.insert(index) }
    }
    while places.count > blocks.count {
      changed = true
      remove(places.count - 1)
      alive.remove(places.count - 1)
      places.removeLast()
    }
    if changed { arrange() }
  }

  private func make(_ block: Block, birth: CFTimeInterval?) -> Piece {
    Piece.make(block, style: style, width: width, colour: colour, words: words, birth: birth)
  }

  private func remove(_ index: Int) {
    places[index].piece.drop()
    places[index].view?.removeFromSuperview()
    places[index].view = nil
  }

  private func arrange() {
    var y: CGFloat = 0
    for index in places.indices {
      let piece = places[index].piece
      y += piece.gap(after: index > 0 ? places[index - 1].piece.block : nil)
      places[index].top = y
      if let view = places[index].view {
        let frame = CGRect(x: origin.x, y: origin.y + y, width: width, height: piece.height)
        if view.frame != frame { view.frame = frame }
      }
      y += piece.height
    }
    height = y
    show(visible)
  }

  func attach(to host: UIView, at origin: CGPoint) {
    if self.host !== host { detach() }
    self.host = host
    self.origin = origin
    arrange()
  }

  func detach() {
    for index in places.indices { remove(index) }
    host = nil
    visible = .null
  }

  /// `area` in the coordinates of the page.
  func show(_ area: CGRect) {
    visible = area
    guard let host, !area.isNull else { return }
    for index in places.indices {
      let place = places[index]
      let near = place.top < area.maxY && place.top + place.piece.height > area.minY
      if near {
        if place.view == nil {
          let view = place.piece.makeView()
          view.frame = CGRect(x: origin.x, y: origin.y + place.top, width: width, height: place.piece.height)
          UIView.performWithoutAnimation { host.addSubview(view) }
          places[index].view = view
        }
        place.piece.show(area.offsetBy(dx: 0, dy: -place.top))
      } else if place.view != nil {
        remove(index)
      }
    }
  }

  func tick(_ now: CFTimeInterval) -> Bool {
    for index in alive where index >= places.count || !places[index].piece.tick(now) { alive.remove(index) }
    return !alive.isEmpty
  }

  func settle() {
    alive = []
    places.forEach { $0.piece.settle() }
  }

  func target(at point: CGPoint) -> Target? {
    guard let place = places.first(where: { point.y >= $0.top - 8 && point.y <= $0.top + $0.piece.height + 8 }) else { return nil }
    return place.piece.target(at: CGPoint(x: point.x, y: point.y - place.top))
  }

  var targets: [(url: String, title: String)] { places.flatMap(\.piece.targets) }

  /// Where the blocks stand, for the screen reader.
  var stops: [(block: Block, frame: CGRect, links: [(url: String, title: String)])] {
    places.compactMap { place in
      if case .rule = place.piece.block { return nil }
      return (place.piece.block, CGRect(x: 0, y: place.top, width: width, height: place.piece.height), place.piece.targets)
    }
  }
}
