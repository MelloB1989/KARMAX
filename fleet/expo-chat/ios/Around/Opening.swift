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

    init(_ text: String, width: CGFloat, style: Style) {
      box = TextBox(Typeset.plain(text, .tight, style: style), width: width - 18 * 2)
      super.init(frame: CGRect(x: 0, y: 0, width: width, height: max(box.size.height + style.space(28), 52)))
      pressScale = 0.985
      backgroundColor = style.palette.surface
      layer.cornerRadius = min(style.radius.bubble, bounds.height / 2)
      layer.cornerCurve = .continuous
      box.put(in: self, x: 18, y: ((bounds.height - box.size.height) / 2).rounded())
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
      let given = Opening.balanced(greeting, most: min(inner, 320 * style.factor(.display)), style: style)
      let made = TextBox(Typeset.plain(greeting, .display, style: style, centred: true), width: given)
      let canvas = made.put(in: title, x: 0, y: 0)
      // The lines are centred in the width they were given, not in their own.
      canvas.frame = CGRect(x: ((inner - given) / 2).rounded(), y: 0, width: given, height: made.size.height)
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

  /// The narrowest width that needs no more lines: so none of them is a single
  /// short word.
  private static func balanced(_ text: String, most: CGFloat, style: Style) -> CGFloat {
    func height(_ width: CGFloat) -> CGFloat {
      TextLayout(Typeset.plain(text, .display, style: style), width: width).size.height
    }
    let wanted = height(most)
    var low = most / 3, high = most
    while high - low > 2 {
      let middle = (low + high) / 2
      if height(middle) > wanted { low = middle } else { high = middle }
    }
    return ceil(high)
  }

  func remove() { views.forEach { $0.removeFromSuperview() } }

  /// Lays all out in a page of this height. Returns the middle of the figure
  /// and the height that is needed.
  func arrange(height: CGFloat, figure: CGFloat, style: Style, width: CGFloat) -> (figure: CGPoint, height: CGFloat) {
    let gap: CGFloat = 8
    let list = starters.reduce(0) { $0 + $1.bounds.height + gap }
    let head = figure + 44 + title.bounds.height
    let free = height - list - head
    let top = max((free * 0.5).rounded(), 28)
    title.frame.origin = CGPoint(x: style.gutter, y: top + figure + 44)
    var y = max(height - list, title.frame.maxY + 32)
    for view in starters {
      view.center = CGPoint(x: width / 2, y: y + view.bounds.height / 2)
      y += view.bounds.height + gap
    }
    return (CGPoint(x: width / 2, y: top + figure / 2), y)
  }
}
