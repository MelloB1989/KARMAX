import UIKit

/// Shows a TextLayout. Long texts are cut into tiles, so that a page of any
/// length costs only what is on the screen, and growing at the end leaves the
/// tiles above exactly as they are.
@MainActor
final class TextCanvas: UIView {
  static let tile: CGFloat = 384
  /// Letters may reach out of their line a little; tiles are that much wider.
  static let bleed: CGFloat = 6

  let layout: TextLayout
  private var tiles: [Int: Tile] = [:]
  private var flash: CAShapeLayer?
  private var ground: CAShapeLayer?

  init(_ layout: TextLayout) {
    self.layout = layout
    super.init(frame: CGRect(origin: .zero, size: layout.size))
    isOpaque = false
    isUserInteractionEnabled = false
  }

  required init?(coder: NSCoder) { nil }

  /// Brings the tiles in line with what can be seen, in own coordinates.
  func show(_ visible: CGRect) {
    let area = visible.intersection(CGRect(x: -20, y: 0, width: max(bounds.width, 1) + 40, height: max(layout.size.height, 1)))
    guard !area.isNull, area.height > 0 else {
      tiles.values.forEach { $0.removeFromSuperview() }
      tiles = [:]
      return
    }
    let first = Int(area.minY / TextCanvas.tile), last = Int(max(area.maxY - 0.01, 0) / TextCanvas.tile)
    for (index, tile) in tiles where index < first - 1 || index > last + 1 {
      tile.removeFromSuperview()
      tiles[index] = nil
    }
    for index in first...last {
      let frame = CGRect(
        x: -TextCanvas.bleed, y: CGFloat(index) * TextCanvas.tile, width: bounds.width + TextCanvas.bleed * 2,
        height: TextCanvas.tile)
      if let tile = tiles[index] {
        if tile.frame.width != frame.width { tile.frame = frame; tile.setNeedsDisplay() }
        continue
      }
      let tile = Tile(frame: frame)
      tile.canvas = self
      tiles[index] = tile
      UIView.performWithoutAnimation { addSubview(tile) }
    }
  }

  func redraw(_ area: CGRect? = nil) {
    for tile in tiles.values {
      guard let area else { tile.setNeedsDisplay(); continue }
      let part = area.intersection(tile.frame)
      if !part.isNull { tile.setNeedsDisplay(part.offsetBy(dx: -tile.frame.minX, dy: -tile.frame.minY)) }
    }
  }

  fileprivate func draw(_ rect: CGRect, of tile: Tile) {
    guard let context = UIGraphicsGetCurrentContext() else { return }
    context.translateBy(x: -tile.frame.minX, y: -tile.frame.minY)
    // Lines at the seam belong to both tiles; each draws its half of them.
    layout.draw(in: rect.offsetBy(dx: tile.frame.minX, dy: tile.frame.minY), now: CACurrentMediaTime())
  }

  /// A soft ground behind a link while it is touched.
  func highlight(_ range: NSRange?, colour: UIColor) {
    flash?.removeFromSuperlayer()
    flash = nil
    guard let range else { return }
    let path = UIBezierPath()
    for rect in layout.rects(of: range) { path.append(UIBezierPath(roundedRect: rect.insetBy(dx: -4, dy: 0), cornerRadius: 7)) }
    let shape = CAShapeLayer()
    shape.path = path.cgPath
    shape.fillColor = colour.cgColor
    layer.insertSublayer(shape, at: 0)
    flash = shape
  }

  /// The ground of words that are marked.
  func mark(_ range: NSRange?, colour: UIColor) {
    ground?.removeFromSuperlayer()
    ground = nil
    guard let range, range.length > 0 else { return }
    let path = UIBezierPath()
    for rect in layout.rects(of: range) { path.append(UIBezierPath(rect: rect)) }
    let shape = CAShapeLayer()
    shape.path = path.cgPath
    shape.fillColor = colour.cgColor
    layer.insertSublayer(shape, at: 0)
    ground = shape
  }

  fileprivate final class Tile: UIView {
    weak var canvas: TextCanvas?

    override init(frame: CGRect) {
      super.init(frame: frame)
      isOpaque = false
      backgroundColor = .clear
      contentMode = .redraw
      isUserInteractionEnabled = false
    }

    required init?(coder: NSCoder) { nil }

    override func draw(_ rect: CGRect) { canvas?.draw(rect, of: self) }
  }
}
