import UIKit

/// What rows need from the chat.
@MainActor
protocol RowHost: AnyObject {
  var style: Style { get }
  var words: JSON { get }
  /// The row has another height now. Those below it move there.
  func rowChanged(_ row: Row, animated: Bool)
  /// Lets the page as it is seen now fade out over what it becomes. False when
  /// that cannot be, and then nothing has happened.
  func dissolve() -> Bool
  func rowNeedsTicks()
  /// How many lines of a person's message stay when it is cut; 0 cuts none.
  var promptLines: Int { get }
  /// Where the pictures of the messages are on the device.
  var pictures: [String: String] { get }
  /// These come into sight and are not on the device yet.
  func want(_ files: [String])
  /// Shows all of a message that was cut, or cuts it again.
  func turn(_ row: MineRow)
  func send(_ name: String, _ payload: JSON)
  func menu(for row: Row) -> UIMenu?
  /// Scrolls so that this part of the row can be seen above the keyboard.
  func bringIntoView(_ row: Row, _ area: CGRect)
  /// Words of an answer have just come out.
  func wordsCame()
  /// A streamed answer stands there whole.
  func answerArrived(_ row: Row)
  /// The work that goes on is at another step.
  func stepCame()
}

/// One item of the conversation. It lives as long as the item does and holds
/// what belongs to it (the layout, what is unfolded, what was chosen); its view
/// exists only near the screen.
@MainActor
class Row: NSObject, UIContextMenuInteractionDelegate {
  private(set) var item: Item
  unowned let host: RowHost
  private(set) var view: UIView?
  /// nil until it was measured for the present width and style.
  private(set) var height: CGFloat?
  private(set) var width: CGFloat = 0
  var hidden = false { didSet { view?.alpha = hidden ? 0 : 1 } }

  var style: Style { host.style }
  var words: JSON { host.words }
  var gutter: CGFloat { style.gutter }

  init(_ item: Item, host: RowHost) {
    self.item = item
    self.host = host
    super.init()
  }

  static func make(_ item: Item, host: RowHost, live: Bool) -> Row {
    switch item.content {
    case .mine: return MineRow(item, host: host)
    case .answer: return AnswerRow(item, host: host, live: live)
    case .work: return WorkRow(item, host: host)
    case .question: return QuestionRow(item, host: host)
    case .card: return CardRow(item, host: host)
    case .notice: return NoticeRow(item, host: host)
    case .day: return DayRow(item, host: host)
    }
  }

  func canBecome(_ other: Item) -> Bool {
    switch (item.content, other.content) {
    case (.mine, .mine), (.answer, .answer), (.work, .work), (.question, .question), (.card, .card), (.notice, .notice), (.day, .day):
      return true
    default: return false
    }
  }

  /// The item in its new state.
  final func become(_ new: Item) {
    let old = item
    item = new
    changed(from: old)
  }

  final func measure(_ width: CGFloat) -> CGFloat {
    if let height, self.width == width { return height }
    self.width = width
    let made = layout(width)
    height = made
    return made
  }

  /// Theme, text size or words are others now: all that was made of them goes.
  final func restyle() {
    if let height { before = (width, height) }
    height = nil
    drop()
    reset()
  }

  /// To be called when the content has another height now.
  final func resize(animated: Bool) {
    height = nil
    host.rowChanged(self, animated: animated)
  }

  final func setHeight(_ new: CGFloat) { height = new }

  final func makeViewIfNeeded() -> UIView {
    if let view { return view }
    let made = makeView()
    made.alpha = hidden ? 0 : 1
    view = made
    return made
  }

  final func drop() {
    guard view != nil else { return }
    willDrop()
    view?.removeFromSuperview()
    view = nil
  }

  /// How high it was before a change of the looks: other colours leave every
  /// height as it is, and then the page does not move by a point.
  private var before: (width: CGFloat, height: CGFloat)?

  final func guess(_ width: CGFloat) -> CGFloat {
    if let before, before.width == width { return before.height }
    return estimate(width)
  }

  /// Where the parts of it begin that keep their words in every width.
  var partTops: [Double] { [0] }

  /// A guess for rows that were never near the screen.
  func estimate(_ width: CGFloat) -> CGFloat { 80 }

  /// How long those below take to make room when this one changes.
  var changeTime: TimeInterval { 0.42 }

  /// It came while somebody looks.
  func arrive() {
    guard let view else { return }
    view.alpha = 0
    if !style.reduceMotion { view.transform = CGAffineTransform(translationX: 0, y: 10) }
    Motion.spring(style, 0.36) {
      view.alpha = 1
      view.transform = .identity
    }
  }

  /// A card rises.
  final func rise() {
    guard let view else { return }
    view.alpha = 0
    if !style.reduceMotion { view.transform = CGAffineTransform(translationX: 0, y: 28).scaledBy(x: 0.97, y: 0.97) }
    Motion.spring(style, 0.42) {
      view.alpha = 1
      view.transform = .identity
    }
  }

  // What a kind of row does itself.
  func changed(from old: Item) {}
  func reset() {}
  func layout(_ width: CGFloat) -> CGFloat { 0 }
  func makeView() -> UIView { UIView() }
  func willDrop() {}
  /// The part near the screen, in own coordinates.
  func show(_ visible: CGRect) {}
  func tick(_ now: CFTimeInterval, _ dt: CFTimeInterval) -> Bool { false }
  /// Clean text, for the menu.
  var plain: String { "" }
  /// The view that is lifted out when the menu opens.
  var lifted: UIView? { view }
  var liftedRadius: CGFloat { 16 }

  /// Room above it, given who stands there.
  func gap(after previous: Row?) -> CGFloat {
    guard let previous else { return 0 }
    let base = style.space(style.itemGap)
    // The two sides of a conversation stand a little further apart than several of one person.
    if let before = previous as? MineRow, let mine = self as? MineRow { return before.isTheirs == mine.isTheirs ? 6 : (base * 0.5).rounded() }
    if let work = self as? WorkRow, !work.runs { return (base * 0.75).rounded() }
    if previous is WorkRow, self is AnswerRow { return (base * 0.5).rounded() }
    return base
  }

  // MARK: The menu

  final func addMenu(to view: UIView) { view.addInteraction(UIContextMenuInteraction(delegate: self)) }

  func contextMenuInteraction(_ interaction: UIContextMenuInteraction, configurationForMenuAtLocation location: CGPoint)
    -> UIContextMenuConfiguration?
  {
    guard let menu = host.menu(for: self) else { return nil }
    return UIContextMenuConfiguration(identifier: nil, previewProvider: nil) { _ in menu }
  }

  func contextMenuInteraction(
    _ interaction: UIContextMenuInteraction, configuration: UIContextMenuConfiguration,
    highlightPreviewForItemWithIdentifier identifier: any NSCopying
  ) -> UITargetedPreview? { preview() }

  func contextMenuInteraction(
    _ interaction: UIContextMenuInteraction, configuration: UIContextMenuConfiguration,
    dismissalPreviewForItemWithIdentifier identifier: any NSCopying
  ) -> UITargetedPreview? { preview() }

  private func preview() -> UITargetedPreview? {
    guard let view = lifted, view.window != nil else { return nil }
    let parameters = UIPreviewParameters()
    let isBubble = self is MineRow
    parameters.backgroundColor = isBubble ? .clear : style.palette.background
    let area = isBubble ? view.bounds : view.bounds.insetBy(dx: gutter - 12, dy: -10)
    parameters.visiblePath = UIBezierPath(roundedRect: area, cornerRadius: isBubble ? liftedRadius : 18)
    return UITargetedPreview(view: view, parameters: parameters)
  }
}

/// A row made of a ground with things on it that is built anew when its item
/// changes. The ground stays and takes its new size with a spring, what was on
/// it fades over into what is on it now.
@MainActor
class BoxRow: Row {
  private(set) var ground: UIView?
  private(set) weak var content: UIView?

  /// The ground within the row.
  func groundInsets() -> UIEdgeInsets { UIEdgeInsets(top: 0, left: gutter, bottom: 0, right: gutter) }
  func dress(_ ground: UIView) {}
  /// Puts things on the ground, at places `layout` has worked out.
  func build(on content: UIView) {}
  /// What is new is the same but for a detail: nothing fades, and `swapped`
  /// moves the detail. `build` runs without animations, so nothing can there.
  var swaps: Bool { false }
  func swapped(from old: UIView?) {}

  final override func makeView() -> UIView {
    let made = UIView(frame: CGRect(x: 0, y: 0, width: width, height: height ?? 0))
    let ground = UIView(frame: made.bounds.inset(by: groundInsets()))
    ground.autoresizingMask = [.flexibleWidth, .flexibleHeight]
    dress(ground)
    made.addSubview(ground)
    let content = sheet(on: ground)
    build(on: content)
    ground.addSubview(content)
    self.ground = ground
    self.content = content
    return made
  }

  /// What carries the things on the ground. It has the ground's size at any time: iOS gives no
  /// touch to what lies outside the view that carries it, though one can see it there.
  private func sheet(on ground: UIView) -> UIView {
    let made = UIView(frame: ground.bounds)
    made.autoresizingMask = [.flexibleWidth, .flexibleHeight]
    return made
  }

  final func refresh(animated: Bool) {
    if let ground, view != nil {
      let old = content
      let fresh = sheet(on: ground)
      let before = height
      setHeight(layout(width))
      // Without movement another height is one cross-fade of the whole page, not
      // one within the box while everything around it jumps.
      let animated = animated && !(style.reduceMotion && height != before && host.dissolve())
      dress(ground)
      UIView.performWithoutAnimation {
        self.build(on: fresh)
        ground.addSubview(fresh)
      }
      content = fresh
      if animated, swaps {
        swapped(from: old)
        old?.removeFromSuperview()
      } else if animated {
        fresh.alpha = 0
        UIView.animate(withDuration: 0.14, delay: 0, options: [.curveEaseIn, .allowUserInteraction]) {
          old?.alpha = 0
        } completion: { _ in old?.removeFromSuperview() }
        UIView.animate(withDuration: 0.26, delay: 0.06, options: [.curveEaseOut, .allowUserInteraction]) { fresh.alpha = 1 }
      } else {
        old?.removeFromSuperview()
      }
      host.rowChanged(self, animated: animated)
    } else {
      resize(animated: false)
    }
  }

  override func willDrop() { ground = nil }
}
