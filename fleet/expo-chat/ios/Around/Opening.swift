import UIKit

/// What stands in an empty chat, apart from the figure: a line, and what one
/// could ask.
@MainActor
final class Opening {
  let title = UIView()
  private var box: TextBox?
  private(set) var starters: [Starter] = []
  var views: [UIView] { [title] + starters }

  @MainActor
  final class Starter: PressControl {
    private let box: TextBox
    private let arrow = UIImageView()

    init(_ text: String, width: CGFloat, style: Style) {
      box = TextBox(Typeset.plain(text, .body, style: style), width: width - 18 * 2 - style.space(22))
      super.init(frame: CGRect(x: 0, y: 0, width: width, height: max(box.size.height + style.space(24), 48)))
      pressScale = 0.985
      backgroundColor = style.palette.surface
      layer.cornerRadius = min(style.radius.code + 2, bounds.height / 2)
      layer.cornerCurve = .continuous
      box.put(in: self, x: 18, y: ((bounds.height - box.size.height) / 2).rounded())
      arrow.contentMode = .center
      arrow.tintColor = style.palette.muted
      arrow.image = UIImage(
        systemName: "arrow.up",
        withConfiguration: UIImage.SymbolConfiguration(pointSize: style.font(.small).pointSize * 0.95, weight: .semibold))
      arrow.frame = CGRect(x: width - style.space(40), y: 0, width: style.space(26), height: bounds.height)
      addSubview(arrow)
      accessibilityLabel = text
    }

    required init?(coder: NSCoder) { nil }

    /// Where the words stand, for their flight.
    var textOrigin: CGPoint { CGPoint(x: 18, y: (bounds.height - box.size.height) / 2) }
  }

  func build(greeting: String?, starters list: [[String: String]], width: CGFloat, style: Style, use: @escaping (Starter, String) -> Void) {
    remove()
    let inner = width - style.gutter * 2
    title.subviews.forEach { $0.removeFromSuperview() }
    box = nil
    if let greeting, !greeting.isEmpty {
      let made = TextBox(Typeset.plain(greeting, .display, style: style, centred: true), width: inner)
      let canvas = made.put(in: title, x: 0, y: 0)
      // The canvas is as wide as the page: the lines are centred in it.
      canvas.frame.size.width = inner
      canvas.show(canvas.bounds)
      title.frame.size = CGSize(width: inner, height: made.size.height)
      title.isAccessibilityElement = true
      title.accessibilityLabel = greeting
      title.accessibilityTraits = .header
      box = made
    } else {
      title.frame.size = .zero
    }
    starters = list.compactMap { entry in
      guard let text = entry["text"] else { return nil }
      let view = Starter(text, width: inner, style: style)
      view.onTap = { [weak view] in if let view { use(view, entry["send"] ?? text) } }
      return view
    }
  }

  func remove() { views.forEach { $0.removeFromSuperview() } }

  /// Lays all out in a page of this height. Returns the middle of the figure
  /// and the height that is needed.
  func arrange(height: CGFloat, figure: CGFloat, style: Style, width: CGFloat) -> (figure: CGPoint, height: CGFloat) {
    let gap: CGFloat = 8
    let list = starters.reduce(0) { $0 + $1.bounds.height + gap }
    let head = figure + style.space(30) + title.bounds.height
    let free = height - list - head
    let top = max((free * 0.46).rounded(), 28)
    title.frame.origin = CGPoint(x: style.gutter, y: top + figure + style.space(30))
    var y = max(height - list, title.frame.maxY + 32)
    for view in starters {
      view.center = CGPoint(x: width / 2, y: y + view.bounds.height / 2)
      y += view.bounds.height + gap
    }
    return (CGPoint(x: width / 2, y: top + figure / 2), y)
  }
}
