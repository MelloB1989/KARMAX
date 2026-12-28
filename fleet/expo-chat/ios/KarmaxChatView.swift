import ExpoModulesCore
import UIKit

/// The chat: the list, the figure that lives in it, and the composer over it.
///
/// One clock drives everything that belongs together: words coming out, the end
/// of the page gliding into view, the figure going down with it and a sent text
/// on its way up. So these never drift apart by a frame.
final class KarmaxChatView: ExpoView, RowHost, UIScrollViewDelegate {
  // What React sets; `update` then takes it in.
  var rows: [[String]] = []
  var presence: [String: Any] = [:]
  var theme: [String: Any] = [:]
  var words: [String: Any] = [:]
  var composer: [String: Any] = [:]
  var greeting: String?
  var starters: [[String: String]] = []
  var hasOlder = false
  var promptLines = 10 {
    didSet { if promptLines != oldValue { linesChanged = true } }
  }
  private var linesChanged = false
  var pictures: [String: String] = [:] {
    didSet { if pictures != oldValue { picturesChanged = true } }
  }
  private var picturesChanged = false
  /// Asked for already, and what is asked for with the next turn of the loop.
  private var asked: Set<String> = []
  private var wanted: [String] = []
  private var preview: Preview?
  var insets: [String: Double] = [:]

  let onSend = EventDispatcher()
  let onStop = EventDispatcher()
  let onAttach = EventDispatcher()
  let onAnswer = EventDispatcher()
  let onAction = EventDispatcher()
  let onLink = EventDispatcher()
  let onDraft = EventDispatcher()
  let onOlder = EventDispatcher()
  let onRetry = EventDispatcher()
  let onChoice = EventDispatcher()
  let onPaste = EventDispatcher()
  let onFile = EventDispatcher()
  let onFileRemove = EventDispatcher()
  let onFileRetry = EventDispatcher()
  let onPictures = EventDispatcher()

  private(set) var style: Style

  private let list = ListView()
  private let moon = MoonView()
  private let aurora = AuroraView()
  private let label = UILabel()
  private let opening = Opening()
  private let veil = Veil()
  private let head = Veil()
  private let pane = Composer()
  private let below = Below()
  private let older = UIActivityIndicatorView(style: .medium)
  private var paneHeight: NSLayoutConstraint!
  private var paneRest: NSLayoutConstraint!

  private var known: [String: (json: String, row: Row)] = [:]
  /// Sent from here and not yet among the rows.
  private var mine: [Row] = []
  /// They came after an answer that is still being written, and are not in the list yet.
  private var waits: [Row] = []
  private var early: [String: [(from: Int, blocks: [Block], done: Bool)]] = [:]
  private var opened = false
  private var askedAt: String?
  private var styledWith: (theme: NSDictionary, words: NSDictionary)?
  private var looks = UITraitCollection()
  private weak var leaving: UIView?
  private var composerShown: NSDictionary?
  private var greetingShown: (String?, [[String: String]])?
  private var isEmpty = true
  private var lastWidth: CGFloat = 0
  /// The width changes: what is read stays where it is, and nothing glides.
  private var widens = false
  /// It has stood in the window as it is: from now on a change of size is a movement.
  private var settled = false

  // The figure
  static let small: CGFloat = 26
  static let large: CGFloat = 112
  private var moonGoal = CGPoint.zero
  private var moonPlaced = false
  private var moonSize = KarmaxChatView.large
  private var drawnSize: CGFloat = 0
  private var state = Presence()
  /// Between sending and the server's first word it already thinks.
  private var eager = false
  private var eagerEnd: DispatchWorkItem?
  private var moonRests = false
  /// The empty chat has come in once.
  private var risen = false
  private var wrote = false
  private var resting: DispatchWorkItem?

  private var link: CADisplayLink?
  private var last: CFTimeInterval = 0
  private var flight: Flight?
  private var draftWait: DispatchWorkItem?
  private var draft: String?
  private let selection = Selection()

  required init(appContext: AppContext? = nil) {
    style = Style(theme: [:], traits: .current)
    super.init(appContext: appContext)
    clipsToBounds = true
    list.delegate = self
    list.onArrange = { [weak self] shift in self?.placeFigure(shift) }
    let tap = QuietTap(target: self, action: #selector(tapped(_:)))
    tap.cancelsTouchesInView = false
    list.addGestureRecognizer(tap)
    addSubview(list)
    aurora.alpha = 0
    list.addSubview(aurora)
    list.addSubview(older)
    list.addSubview(label)
    list.addSubview(moon)
    addSubview(veil)
    head.fromTop = true
    addSubview(head)
    addSubview(below)
    addSubview(pane)
    label.alpha = 0

    pane.translatesAutoresizingMaskIntoConstraints = false
    paneHeight = pane.heightAnchor.constraint(equalToConstant: 48)
    paneRest = pane.bottomAnchor.constraint(lessThanOrEqualTo: bottomAnchor, constant: -8)
    let low = pane.bottomAnchor.constraint(equalTo: bottomAnchor)
    low.priority = .defaultHigh
    let wide = pane.widthAnchor.constraint(equalTo: widthAnchor, constant: -24)
    wide.priority = .defaultHigh
    NSLayoutConstraint.activate([
      paneHeight, paneRest, low, wide,
      pane.widthAnchor.constraint(lessThanOrEqualToConstant: 744),
      pane.centerXAnchor.constraint(equalTo: centerXAnchor),
      pane.bottomAnchor.constraint(lessThanOrEqualTo: keyboardLayoutGuide.topAnchor, constant: -8),
    ])

    pane.onSend = { [weak self] text, files in self?.sendWritten(text, files) }
    pane.onStop = { [weak self] in self?.stopNow() }
    pane.onAttach = { [weak self] id in self?.onAttach(id.map { ["id": $0] } ?? [:]) }
    pane.onFile = { [weak self] id in self?.onFile(["file": id]) }
    pane.onFileRemove = { [weak self] id in self?.onFileRemove(["file": id]) }
    pane.onFileRetry = { [weak self] id in self?.onFileRetry(["file": id]) }
    pane.field.onFiles = { [weak self] in self?.took($0) }
    addInteraction(UIDropInteraction(delegate: self))
    listenToTheMouse()
    pane.onChoice = { [weak self] id, value in self?.onChoice(["id": id, "value": value]) }
    pane.onText = { [weak self] text in self?.note(draft: text) }
    pane.onHeight = { [weak self] in self?.sizePane() }
    below.onTap = { [weak self] in self?.scrollToEnd(animated: true) }

    let centre = NotificationCenter.default
    for name in [UIAccessibility.reduceMotionStatusDidChangeNotification, UIAccessibility.reduceTransparencyStatusDidChangeNotification] {
      centre.addObserver(self, selector: #selector(looksChanged), name: name, object: nil)
    }
    centre.addObserver(self, selector: #selector(surfaceCame), name: MoonSurface.came, object: nil)
    centre.addObserver(self, selector: #selector(wentAway), name: UIApplication.didEnterBackgroundNotification, object: nil)
    centre.addObserver(self, selector: #selector(keyboardComes), name: UIResponder.keyboardWillShowNotification, object: nil)
  }

  // MARK: - What React says

  func update() {
    takeStyle()
    if linesChanged {
      linesChanged = false
      list.rows.forEach { if $0 is MineRow { $0.restyle() } }
      list.remeasure()
    }
    if picturesChanged {
      picturesChanged = false
      // One that is there, or could not be had, may be asked for again when it is gone from the list.
      asked.subtract(pictures.keys)
      list.rows.forEach { ($0 as? MineRow)?.fill() }
    }
    if composerShown != composer as NSDictionary {
      let first = composerShown == nil
      composerShown = composer as NSDictionary
      pane.apply(composer, style: style, words: words)
      if first, let draft = composer["draft"] as? String, !draft.isEmpty { pane.set(draft) }
    }
    paneRest.constant = -(CGFloat(insets["bottom"] ?? 0) + 8)
    takeRows()
    state = Presence(presence)
    if state.state != .idle { eager = false }
    showPresence()
    setNeedsLayout()
  }

  private func takeStyle(force: Bool = false) {
    let now = (theme: theme as NSDictionary, words: words as NSDictionary)
    if !force, let before = styledWith, before.theme == now.theme, before.words == now.words { return }
    if styledWith != nil { dissolve() }
    let first = styledWith == nil
    styledWith = now
    let scheme: UIUserInterfaceStyle =
      theme["scheme"] as? String == "dark" ? .dark : theme["scheme"] as? String == "light" ? .light : .unspecified
    if overrideUserInterfaceStyle != scheme { overrideUserInterfaceStyle = scheme }
    looks = wantedLooks()
    style = Style(theme: theme, traits: looks)
    if lastWidth > 0 { style.fit(lastWidth) }
    if let picture = style.moonPicture {
      MoonSurface.read(picture, side: Int((KarmaxChatView.large * UIScreen.main.scale).rounded()))
    }
    backgroundColor = style.palette.background
    list.indicatorStyle = style.isDark ? .white : .black
    veil.apply(style.palette.background)
    head.apply(style.palette.background)
    below.apply(style, words: words)
    label.font = style.font(.body)
    label.textColor = style.palette.muted
    older.color = style.palette.muted
    aurora.apply(style)
    if composerShown != nil { pane.apply(composer, style: style, words: words) }
    greetingShown = nil
    // The rows are made anew: marked words that nobody sees marked must not be copied.
    selection.clear()
    let writing = list.rows.lazy.compactMap { ($0 as? QuestionRow)?.focused }.first
    (list.rows + waits).forEach { $0.restyle() }
    list.remeasure()
    // Whoever is writing an answer of their own goes on writing it.
    writing?()
    if isEmpty, !first { opening.views.forEach { $0.removeFromSuperview() } }
    if isEmpty { showOpening() }
    showPresence()
  }

  /// The appearance and the text size the style is made for. `system` is what
  /// stands around this view: its own traits follow a moment later.
  private func wantedLooks() -> UITraitCollection {
    let around = superview?.traitCollection ?? traitCollection
    guard overrideUserInterfaceStyle != .unspecified else { return around }
    return UITraitCollection(traitsFrom: [around, UITraitCollection(userInterfaceStyle: overrideUserInterfaceStyle)])
  }

  /// Other colours come over the old ones, everywhere at once. Not while a
  /// finger moves the page, and not in the background, where the system takes
  /// its pictures of both appearances.
  @discardableResult
  func dissolve() -> Bool {
    guard window != nil, lastWidth > 0, !list.isTracking, !list.isDecelerating,
      UIApplication.shared.applicationState == .active, let old = snapshotView(afterScreenUpdates: false)
    else { return false }
    leaving?.removeFromSuperview()
    leaving = old
    old.frame = bounds
    old.isUserInteractionEnabled = false
    old.accessibilityElementsHidden = true
    addSubview(old)
    UIView.animate(withDuration: 0.3, delay: 0, options: [.curveEaseInOut, .allowUserInteraction]) {
      old.alpha = 0
    } completion: { _ in old.removeFromSuperview() }
    return true
  }

  @objc private func looksChanged() { takeStyle(force: true) }

  /// The app's picture of the moon is there, or is not waited for any more. Nothing changes its place for it.
  @objc private func surfaceCame() {
    guard style.moonPicture != nil else { return }
    moon.surfaceCame()
    var views: [UIView] = [list]
    while let view = views.popLast() {
      if let text = view as? TextCanvas { text.redraw() }
      views += view.subviews
    }
  }

  override func traitCollectionDidChange(_ previous: UITraitCollection?) {
    super.traitCollectionDidChange(previous)
    guard styledWith != nil else { return }
    let wanted = wantedLooks()
    if looks.userInterfaceStyle != wanted.userInterfaceStyle
      || looks.preferredContentSizeCategory != wanted.preferredContentSizeCategory
    {
      takeStyle(force: true)
    }
  }

  private func takeRows() {
    var next: [String: (json: String, row: Row)] = [:]
    var order: [Row] = []
    var changed: [(Row, Item)] = []
    var added: [Row] = []
    var fresh = Set(waits.map(ObjectIdentifier.init))
    // Only what comes after what is there comes now. Older ones, and another
    // conversation, stand there from the beginning.
    var after = !mine.isEmpty
    for pair in rows where pair.count == 2 && next[pair[0]] == nil {
      let (id, json) = (pair[0], pair[1])
      if let old = known[id], old.json == json {
        next[id] = old
        order.append(old.row)
        after = true
        continue
      }
      guard let raw = Reader.parse(json) as? JSON, let item = Reader.item(raw) else { continue }
      if known[id] != nil { after = true }
      let present = known[id]?.row ?? mine.first { $0.item.id == id }
      let row: Row
      if let present, present.canBecome(item) {
        row = present
        if present.item != item { changed.append((present, item)) }
      } else {
        row = Row.make(item, host: self, live: opened && after)
        if after { added.append(row) }
        // Of another kind now, one that waits goes on waiting, and one that is seen stays.
        if after, present.map({ fresh.contains(ObjectIdentifier($0)) }) ?? true { fresh.insert(ObjectIdentifier(row)) }
      }
      next[id] = (json, row)
      order.append(row)
    }
    mine.removeAll { next[$0.item.id] != nil }
    order += mine
    known = next
    // Words may be on their way to an answer that are taken in further down.
    let more = Set(changed.map { ObjectIdentifier($0.0) })
    let (standing, waiting, pushes) = part(order, fresh: fresh) { more.contains(ObjectIdentifier($0)) || self.early[$0.item.id] != nil }
    let came = waits.filter { row in standing.contains { $0 === row } }
    waits = waiting
    let same = standing.count == list.rows.count && zip(standing, list.rows).allSatisfy { $0 === $1 }
    if !same { show(standing, added: came + added.filter { row in !waiting.contains { $0 === row } }) }
    // Only now: a row that changes its height must know its place.
    for (row, item) in changed { row.become(item) }
    for row in order {
      guard !early.isEmpty, let answer = row as? AnswerRow, let waiting = early.removeValue(forKey: row.item.id) else { continue }
      for one in waiting { answer.patch(from: one.from, blocks: one.blocks, done: one.done) }
    }
    if changed.contains(where: { if case .mine(_, _, .failed, _, _) = $0.1.content { return true } else { return false } }) { eager = false }
    if !order.isEmpty { opened = true }
    // Above a message of one's own nothing may move any more.
    if pushes { finishAll() } else { release() }
    placeFigure()
    // What stands beside the figure depends on the last row as well.
    showPresence()
    if style.reduceMotion { _ = follow(0) }
    older.isHidden = !hasOlder
    if askedAt != list.rows.first?.item.id { older.stopAnimating() }
    wake()
  }

  private func show(_ order: [Row], added: [Row]) {
    let wasEmpty = isEmpty
    isEmpty = order.isEmpty
    let more = !list.pinned && added.contains { row in order.last === row }
    if wasEmpty, !isEmpty { leaveOpening() }
    list.set(order)
    if isEmpty { showOpening() }
    guard opened else {
      // The first look: at the end, at rest.
      list.pinned = true
      moonPlaced = false
      list.contentOffset.y = list.endOffset
      list.fill()
      return
    }
    if more { below.news = true }
    for row in added where !((row as? AnswerRow)?.isStreaming ?? false) && !row.hidden { row.arrive() }
  }

  /// The rows that stand on the page and those that wait; `pushes` as in `Waiting`. `more` says that an answer
  /// gets words in a moment.
  private func part(_ rows: [Row], fresh: Set<ObjectIdentifier>, more: (Row) -> Bool = { _ in false }) -> (standing: [Row], waiting: [Row], pushes: Bool) {
    guard !fresh.isEmpty, !style.reduceMotion else { return (rows, [], false) }
    let all = rows.map { row in
      let answer = row as? AnswerRow
      return Waiting(
        writes: answer.map { $0.isWriting || more($0) } ?? false, isNew: fresh.contains(ObjectIdentifier(row)), isMine: row is MineRow)
    }
    let count = Waiting.standing(all)
    return (Array(rows[..<count]), Array(rows[count...]), Waiting.pushes(all))
  }

  /// The words are out: what waited for them comes, up to the next answer that is written.
  private func release() {
    guard !waits.isEmpty else { return }
    let (standing, waiting, _) = part(list.rows + waits, fresh: Set(waits.map(ObjectIdentifier.init)))
    guard waiting.count < waits.count else { return }
    let came = Array(waits.prefix(waits.count - waiting.count))
    waits = waiting
    show(standing, added: came)
    placeFigure()
    showPresence()
    wake()
  }

  /// All words at once, and all that waited for them.
  private func finishAll() {
    list.rows.forEach { ($0 as? AnswerRow)?.finishNow() }
    showPresence()
    while !waits.isEmpty {
      let count = waits.count
      release()
      list.rows.forEach { ($0 as? AnswerRow)?.finishNow() }
      showPresence()
      if waits.count == count { break }
    }
  }

  func patch(id: String, from: Int, blocks: String, done: Bool) {
    let parsed = Reader.blocks(Reader.parse(blocks))
    if let row = known[id]?.row as? AnswerRow {
      row.patch(from: from, blocks: parsed, done: done)
      if !list.pinned { below.news = true; setNeedsLayout() }
    } else {
      early[id, default: []].append((from, parsed, done))
    }
  }

  func scrollToEnd(animated: Bool) {
    list.pinned = true
    below.news = false
    below.show(false)
    let far = list.bounds.height * 1.3
    if !animated || style.reduceMotion {
      list.contentOffset.y = list.endOffset
    } else if list.distanceToEnd > far {
      // From far away only the last stretch is a movement.
      list.contentOffset.y = list.endOffset - far
    }
    list.fill()
    wake()
  }

  func focusField() { if pane.enabled { pane.field.becomeFirstResponder() } }

  /// `notSent`: the message that did not go. Its bubble was drawn here, and the host never had it.
  func setDraft(_ text: String, notSent: String) {
    if let row = mine.first(where: { $0.item.id == notSent }) {
      mine.removeAll { $0 === row }
      flight?.end()
      flight = nil
      eager = false
      show(list.rows.filter { $0 !== row }, added: [])
      placeFigure()
      showPresence()
      wake()
    }
    pane.restore(text)
  }

  // MARK: - Layout

  override func layoutSubviews() {
    super.layoutSubviews()
    if bounds.width != lastWidth, bounds.width > 0 {
      lastWidth = bounds.width
      let reading = list.reading()
      let writing = list.rows.lazy.compactMap { ($0 as? QuestionRow)?.focused }.first
      widens = true
      style.fit(bounds.width)
      list.frame = bounds
      selection.clear()
      (list.rows + waits).forEach { $0.restyle() }
      sizePane()
      // The pane has its new height at once, and with it the end of the page.
      super.layoutSubviews()
      fitInsets()
      list.rewiden(reading)
      widens = false
      writing?()
      if isEmpty { greetingShown = nil }
    }
    if list.frame.size != bounds.size { list.frame = bounds }
    fitInsets()
    let top = pane.frame.minY
    veil.frame = CGRect(x: 0, y: top - 40, width: bounds.width, height: max(bounds.height - top + 40, 0))
    let above = CGFloat(insets["top"] ?? 0)
    head.isHidden = above <= 0
    head.frame = CGRect(x: 0, y: 0, width: bounds.width, height: above + 12)
    head.fade = 22
    // On an iPad at the right edge: in the margin if that holds it, else over the ends of the lines.
    below.isBeside = traitCollection.userInterfaceIdiom == .pad
    below.bounds.size = below.wanted
    placeBelow()
    if isEmpty { showOpening() }
    // Only after this turn: the pane may still find its height in it.
    if !settled, window != nil, bounds.width > 0 {
      DispatchQueue.main.async { [weak self] in
        guard let self, self.window != nil else { return }
        self.settled = true
      }
    }
  }

  /// Above the field, and above the buttons of a card that stand there.
  private func placeBelow() {
    let size = below.bounds.size
    let spans = list.rows.compactMap { row -> ClosedRange<Double>? in
      guard row.view != nil, let span = (row as? CardRow)?.buttonsSpan, let frame = list.frame(of: row) else { return nil }
      let from = frame.minY - list.contentOffset.y
      return Double(from + span.lowerBound)...Double(from + span.upperBound)
    }
    let top = Clear.top(pane.frame.minY - 14 - size.height, height: size.height, gap: 14, buttons: spans)
    let place = CGPoint(x: below.isBeside ? bounds.width - max(style.gutter, size.width + 2) / 2 : bounds.midX, y: top + size.height / 2)
    // It goes along with the page, and only a leap over the buttons is a movement of its own.
    if below.shown, abs(place.y - below.center.y) > size.height {
      Motion.spring(style, 0.34, damping: 0.8) { self.below.center = place }
    } else {
      below.center = place
    }
  }

  private func sizePane() {
    guard bounds.width > 0 else { return }
    let height = pane.height(min(bounds.width - 24, 744)).rounded()
    guard abs(height - paneHeight.constant) > 0.5 else { return }
    paneHeight.constant = height
    pane.setNeedsLayout()
    // The first time, and after a change that nobody saw, it stands in its place at once.
    guard window != nil, settled, !widens, UIApplication.shared.applicationState != .background else { return setNeedsLayout() }
    Motion.move(style, 0.3) { self.layoutIfNeeded() }
  }

  /// The page ends above the composer, wherever the keyboard carries it.
  private func fitInsets() {
    let top = CGFloat(insets["top"] ?? 0) + 12
    let bottom = bounds.height - pane.frame.minY + 24
    let before = list.contentInset
    guard abs(before.top - top) > 0.1 || abs(before.bottom - bottom) > 0.1 else { return }
    let atTop = list.contentOffset.y <= -before.top + 0.5
    list.contentInset = UIEdgeInsets(top: top, left: 0, bottom: bottom, right: 0)
    list.verticalScrollIndicatorInsets = UIEdgeInsets(top: top - 12, left: 0, bottom: bottom - 24, right: 0)
    guard !list.isTracking, !list.isDecelerating, !isEmpty, !widens else { return }
    let wanted = list.pinned ? list.endOffset : list.contentOffset.y + bottom - before.bottom
    if list.pinned || !atTop { list.contentOffset.y = min(max(wanted, -top), list.endOffset) }
    list.fill()
  }

  // MARK: - The empty chat

  private func showOpening() {
    guard bounds.width > 0 else { return }
    let same = greetingShown.map { $0.0 == greeting && $0.1 == starters } ?? false
    if !same {
      greetingShown = (greeting, starters)
      opening.build(greeting: greeting, starters: starters, width: bounds.width, style: style) { [weak self] view, text in
        self?.sendStarter(view, text)
      }
      opening.views.forEach { list.insertSubview($0, belowSubview: moon) }
    }
    let room = bounds.height - list.contentInset.top - list.contentInset.bottom
    let figure = min(KarmaxChatView.large, max(room * 0.24, 56))
    var (middle, height) = (CGPoint.zero, CGFloat(0))
    let place = {
      (middle, height) = self.opening.arrange(height: room, figure: figure, style: self.style, width: self.bounds.width)
    }
    // What is new has no place to come from.
    if same, settled { place() } else { UIView.performWithoutAnimation(place) }
    list.contentSize = CGSize(width: bounds.width, height: height)
    moonGoal = middle
    moonSize = figure
    aurora.frame = CGRect(x: 0, y: 0, width: bounds.width, height: max(room, 1))
    if settled {
      setMoon(at: middle, size: figure)
    } else {
      UIView.performWithoutAnimation { setMoon(at: middle, size: figure) }
    }
    moonPlaced = true
    label.alpha = 0
    comeIn()
  }

  /// The figure rises, the light behind it grows, the words follow. Once.
  private func comeIn() {
    guard window != nil else { return }
    guard !risen else {
      if aurora.alpha == 0 { UIView.animate(withDuration: 0.7) { self.aurora.alpha = 1 } }
      return
    }
    risen = true
    UIView.animate(withDuration: 0.7, delay: 0, options: [.curveEaseOut, .allowUserInteraction]) { self.aurora.alpha = 1 }
    moon.alpha = 0
    if !style.reduceMotion { moon.transform = CGAffineTransform(translationX: 0, y: 144).scaledBy(x: 0.72, y: 0.72) }
    Motion.spring(style, 0.7) {
      self.moon.alpha = 1
      self.moon.transform = .identity
    }
    for (index, view) in opening.views.enumerated() {
      view.alpha = 0
      if !style.reduceMotion { view.transform = CGAffineTransform(translationX: 0, y: 14) }
      Motion.spring(style, 0.42, delay: index == 0 ? 0.3 : 0.4 + 0.05 * Double(index - 1)) {
        view.alpha = 1
        view.transform = .identity
      }
    }
  }

  private func leaveOpening() {
    let views = opening.views
    greetingShown = nil
    opening.starters.forEach { $0.leaves = true }
    if style.reduceMotion, dissolve() {
      // The figure does not fly to its line: one page fades over into the other.
      aurora.layer.removeAllAnimations()
      aurora.alpha = 0
      views.forEach { $0.removeFromSuperview() }
      return
    }
    // From where they are: rows that come a moment after the view find the
    // greeting not yet there, and it must not flash up over them.
    UIView.animate(withDuration: 0.18, delay: 0, options: [.curveEaseOut, .beginFromCurrentState]) {
      views.forEach { $0.alpha = 0 }
      self.aurora.alpha = 0
    } completion: { _ in
      views.forEach {
        $0.removeFromSuperview()
        $0.alpha = 1
      }
    }
  }

  // MARK: - The figure

  /// Beside the work that is going on, else below everything.
  private func placeFigure(_ shift: CGFloat = 0) {
    guard !isEmpty else { return }
    if moonPlaced, shift != 0 {
      moon.center.y += shift
      label.center.y += shift
      flight?.moon.y += shift
    }
    let radius = KarmaxChatView.small / 2
    for case let row as WorkRow in list.rows where row !== list.rows.last && row.indent != 0 { row.setIndent(0) }
    if let work = list.rows.last as? WorkRow, let frame = list.frame(of: work) {
      work.setIndent(work.runs ? KarmaxChatView.small + 16 : 0)
      if work.runs {
        list.tail = 0
        moonGoal = CGPoint(x: style.gutter + 2 + radius, y: frame.minY + work.headMiddle)
        return landed()
      }
    }
    let gap = style.space(style.itemGap)
    list.tail = gap + KarmaxChatView.small
    moonGoal = CGPoint(x: style.gutter + 2 + radius, y: list.contentEnd + gap + radius)
    landed()
  }

  private func landed() {
    if !moonPlaced, bounds.width > 0 {
      moonPlaced = true
      moonSize = KarmaxChatView.small
      setMoon(at: moonGoal, size: KarmaxChatView.small)
    } else if moonPlaced, style.reduceMotion {
      moonSize = KarmaxChatView.small
      UIView.performWithoutAnimation { setMoon(at: moonGoal, size: KarmaxChatView.small) }
    }
    wake()
  }

  /// The figure is drawn at its size when it rests and only scaled on its way.
  private func setMoon(at point: CGPoint, size: CGFloat, resting: Bool = true) {
    if resting, drawnSize != size {
      drawnSize = size
      moon.transform = .identity
      moon.bounds = CGRect(x: 0, y: 0, width: size * MoonView.room, height: size * MoonView.room)
    } else if drawnSize > 0 {
      let scale = size / drawnSize
      moon.transform = abs(scale - 1) < 0.001 ? .identity : CGAffineTransform(scaleX: scale, y: scale)
    }
    moon.center = point
    let left = point.x + KarmaxChatView.small / 2 + 14
    label.frame = CGRect(x: left, y: point.y - style.line(.body) / 2, width: max(bounds.width - left - style.gutter, 0), height: style.line(.body))
  }

  private func glideMoon(_ dt: CFTimeInterval) -> Bool {
    guard moonPlaced, !isEmpty else { return false }
    let goalSize = KarmaxChatView.small
    // Rows shrink and move in springs of their own. The figure goes with their
    // edge as it is seen, not with where it will be.
    let late = style.reduceMotion ? 0 : lateness()
    let goal = CGPoint(x: moonGoal.x, y: moonGoal.y + late)
    let dx = goal.x - moon.center.x, dy = goal.y - moon.center.y, ds = goalSize - moonSize
    if style.reduceMotion || (abs(dx) < 0.3 && abs(dy) < 0.3 && abs(ds) < 0.3) {
      if moon.center != goal || drawnSize != goalSize || moonSize != goalSize {
        moonSize = goalSize
        setMoon(at: goal, size: goalSize)
      }
      return late != 0
    }
    let part = CGFloat(1 - exp(-dt * KarmaxChatView.pace))
    moonSize += ds * part
    // Never so far behind that it lies on the new lines.
    let from = abs(ds) < 1 ? goal.y - min(dy, style.space(style.itemGap) - 4) : moon.center.y
    setMoon(at: CGPoint(x: moon.center.x + dx * part, y: from + (goal.y - from) * part), size: moonSize, resting: false)
    return true
  }

  /// How far below its place the edge still is that the figure stands at.
  private func lateness() -> CGFloat {
    guard let row = list.rows.last, let view = row.view, let seen = view.layer.presentation()?.frame else { return 0 }
    let beside = (row as? WorkRow)?.runs ?? false
    let late = beside ? seen.minY - view.frame.minY : seen.maxY - view.frame.maxY
    return late > 0.5 ? late : 0
  }

  private func showPresence() {
    var now = state
    let writes = list.rows.contains { ($0 as? AnswerRow)?.isWriting ?? false }
    wrote = writes
    pane.writing = writes
    // The server may be done before the last words are out.
    if writes, now.state == .idle || now.state == .thinking { now.state = .writing }
    if now.state == .idle, eager { now.state = .thinking }
    moon.apply(now, style: style)
    rest(now.state == .idle && !isEmpty)
    let work = (list.rows.last as? WorkRow).flatMap { $0.runs ? $0 : nil }
    let thinks = state.state == .thinking
    let said = (state.label ?? "").isEmpty ? nil : state.label
    work?.think(thinks && !writes ? said : nil)
    // With the first words it thinks no more.
    let text = isEmpty || work != nil || state.state == .idle || (thinks && writes) ? nil : said
    let shown = !(text ?? "").isEmpty
    if shown, label.text != text {
      if label.alpha > 0.5 {
        UIView.transition(with: label, duration: 0.2, options: [.transitionCrossDissolve, .allowUserInteraction]) { self.label.text = text }
      } else {
        label.text = text
      }
    }
    if (label.alpha > 0.5) != shown { UIView.animate(withDuration: 0.25) { self.label.alpha = shown ? 1 : 0 } }
  }

  /// Some seconds after the last word it goes, and comes back with the next one.
  private func rest(_ on: Bool) {
    resting?.cancel()
    resting = nil
    if on {
      guard !moonRests else { return }
      let work = DispatchWorkItem { [weak self] in self?.setRests(true) }
      resting = work
      DispatchQueue.main.asyncAfter(deadline: .now() + 7, execute: work)
    } else if moonRests {
      setRests(false)
    }
  }

  private func setRests(_ on: Bool) {
    moonRests = on
    if !on { moon.isAsleep = false }
    UIView.animate(withDuration: on ? 0.9 : 0.3, delay: 0, options: [.allowUserInteraction, .beginFromCurrentState]) {
      self.moon.alpha = on ? 0 : 1
    } completion: { _ in
      if self.moonRests { self.moon.isAsleep = true }
    }
  }

  // MARK: - Sending

  private func sendWritten(_ text: String, _ files: [ChatFile]) {
    let origin = pane.lift(in: self)
    pane.set("")
    send(text, files, from: origin)
    draftWait?.cancel()
    draft = nil
    onDraft(["text": ""])
  }

  private func sendStarter(_ view: Opening.Starter, _ text: String) {
    guard pane.enabled else { return }
    let origin = view.convert(view.textOrigin, to: self)
    send(text, [], from: origin)
  }

  private func send(_ text: String, _ files: [ChatFile], from origin: CGPoint) {
    Haptic.send()
    let item = Item(
      id: UUID().uuidString.lowercased(), at: Date().timeIntervalSince1970 * 1000,
      content: .mine(text: text, author: nil, state: .sending, files: FilesBox.sorted(files)))
    let row = MineRow(item, host: self)
    flight?.end()
    // What waits belongs above this message, and nothing comes in there later.
    if !waits.isEmpty { finishAll() }
    opened = true
    mine.append(row)
    let flies = !style.reduceMotion && window != nil
    row.hidden = flies
    list.pinned = true
    below.news = false
    below.show(false)
    show(list.rows + [row], added: [row])
    if state.state == .idle { think() }
    placeFigure()
    if flies {
      let (bubble, before) = row.makeBubble()
      flight = Flight(
        row: row, bubble: bubble, before: before, from: CGPoint(x: origin.x - before.frame.minX, y: origin.y - before.frame.minY),
        gap: list.distanceToEnd, moon: moon.center, size: moonSize)
      insertSubview(bubble, aboveSubview: pane)
      bubble.shine(style)
      row.shine()
    }
    showPresence()
    wake()
    var sent: [String: Any] = ["id": item.id, "text": text]
    if !files.isEmpty { sent["files"] = files.map(\.id) }
    onSend(sent)
  }

  /// To unfold a message is no word about the answer that is written below it.
  @objc private func tapped(_ tap: UITapGestureRecognizer) {
    selection.clear()
    if !(list.hitTest(tap.location(in: list), with: nil) is FoldButton) { hurry() }
  }

  /// Whoever taps the page or reads back does not wait for the words either.
  private func hurry() {
    if wrote { finishAll() }
  }

  /// What is here at once; and if there is somebody to stop, stop them.
  private func stopNow() {
    finishAll()
    if pane.canStop { onStop([:]) }
  }

  private func think() {
    eager = true
    eagerEnd?.cancel()
    let end = DispatchWorkItem { [weak self] in
      self?.eager = false
      self?.showPresence()
    }
    eagerEnd = end
    DispatchQueue.main.asyncAfter(deadline: .now() + 20, execute: end)
  }

  private func note(draft text: String) {
    draft = text
    // Beside a list another chat, or the same one over the window, can be there with the next tap.
    // An event of a view that is being taken down may come too late, so nothing waits here.
    if traitCollection.userInterfaceIdiom == .pad { return tellDraft() }
    guard draftWait == nil || draftWait?.isCancelled == true else { return }
    let work = DispatchWorkItem { [weak self] in self?.tellDraft() }
    draftWait = work
    DispatchQueue.main.asyncAfter(deadline: .now() + 0.3, execute: work)
  }

  private func tellDraft() {
    draftWait?.cancel()
    draftWait = nil
    guard let text = draft else { return }
    draft = nil
    onDraft(["text": text])
  }

  override func willMove(toWindow new: UIWindow?) {
    super.willMove(toWindow: new)
    if new == nil {
      tellDraft()
      stop()
    }
  }

  override func didMoveToWindow() {
    super.didMoveToWindow()
    settled = false
    guard window != nil else { return }
    wake()
    setNeedsLayout()
  }

  @objc private func wentAway() {
    tellDraft()
    flight?.end()
    flight = nil
    finishAll()
  }

  // MARK: - The clock

  /// How fast the end of the page and the figure follow, per second.
  static let pace = 14.0

  private func wake() {
    guard link == nil, window != nil else { return }
    last = 0
    let link = CADisplayLink(target: Beat(self), selector: #selector(Beat.tick(_:)))
    link.preferredFrameRateRange = CAFrameRateRange(minimum: 60, maximum: 120, preferred: 120)
    link.add(to: .main, forMode: .common)
    self.link = link
  }

  private func stop() {
    link?.invalidate()
    link = nil
  }

  fileprivate func tick(_ link: CADisplayLink) {
    let now = CACurrentMediaTime()
    let dt = last == 0 ? 1.0 / 60 : min(link.timestamp - last, 0.1)
    last = link.timestamp
    var busy = false
    var writes = false
    for row in list.rows {
      if row.tick(now, dt) { busy = true }
      if let answer = row as? AnswerRow, answer.isWriting { writes = true }
    }
    if writes != wrote { showPresence() }
    // Not under a message on its way: its place would move.
    if !writes, flight == nil, !waits.isEmpty { release() }
    if !waits.isEmpty { busy = true }
    if let flight, !list.isTracking {
      // The bubble, the page and the figure move on one curve.
      busy = true
      let part = flight.advance(dt)
      if list.pinned { list.contentOffset.y = list.endOffset - flight.gap * (1 - part) }
      let way = flight.moonPart
      moonSize = flight.size + (KarmaxChatView.small - flight.size) * way
      setMoon(
        at: CGPoint(x: flight.moon.x + (moonGoal.x - flight.moon.x) * way, y: flight.moon.y + (moonGoal.y - flight.moon.y) * way),
        size: moonSize, resting: way >= 1)
      flight.place(part, in: self, list: list)
      if part >= 1, way >= 1 {
        flight.end()
        self.flight = nil
      }
    } else {
      flight?.end()
      flight = nil
      if follow(dt) { busy = true }
      if glideMoon(dt) { busy = true }
    }
    if !busy, list.measureSome(until: now + 0.004) { busy = true }
    if !busy { stop() }
  }

  /// The end glides into view instead of jumping by a line.
  private func follow(_ dt: CFTimeInterval) -> Bool {
    guard list.pinned, !isEmpty, !list.isTracking, !list.isDecelerating else {
      return false
    }
    let gap = list.distanceToEnd
    if abs(gap) < 0.4 || style.reduceMotion {
      if abs(gap) > 0.01 { list.contentOffset.y = list.endOffset }
      return false
    }
    list.contentOffset.y += gap * CGFloat(1 - exp(-dt * KarmaxChatView.pace))
    return true
  }

  private final class Beat: NSObject {
    weak var chat: KarmaxChatView?
    init(_ chat: KarmaxChatView) { self.chat = chat }
    @MainActor @objc func tick(_ link: CADisplayLink) {
      guard let chat else { return link.invalidate() }
      chat.tick(link)
    }
  }

  // MARK: - Scrolling

  func scrollViewDidScroll(_ scrollView: UIScrollView) {
    guard !isEmpty else { return }
    if list.isTracking || list.isDecelerating {
      list.pinned = list.distanceToEnd < 24
      if list.pinned { below.news = false }
    }
    if list.isDragging, !list.pinned, list.panGestureRecognizer.translation(in: list).y > 0 { hurry() }
    list.fill()
    placeBelow()
    below.show(!list.pinned && list.distanceToEnd > 160)
    askOlder()
  }

  func scrollViewDidEndDragging(_ scrollView: UIScrollView, willDecelerate: Bool) { if !willDecelerate { wake() } }
  func scrollViewDidEndDecelerating(_ scrollView: UIScrollView) { wake() }

  func scrollViewShouldScrollToTop(_ scrollView: UIScrollView) -> Bool {
    list.pinned = false
    hurry()
    return true
  }

  private func askOlder() {
    guard hasOlder, opened, let first = list.rows.first?.item.id, askedAt != first,
      list.contentOffset.y < list.bounds.height, !list.pinned || list.contentSize.height > list.bounds.height
    else { return }
    askedAt = first
    older.center = CGPoint(x: list.bounds.midX, y: -22)
    older.startAnimating()
    onOlder([:])
  }

  @objc private func keyboardComes() {
    guard let wanted = wantedArea, !pane.field.isFirstResponder else { return }
    DispatchQueue.main.async { [weak self] in self?.bringIntoView(wanted.row, wanted.area) }
  }

  private var wantedArea: (row: Row, area: CGRect)?

  // MARK: - RowHost

  func rowChanged(_ row: Row, animated: Bool) {
    let change = { self.list.changed(row, animated: animated) }
    if animated, window != nil { Motion.move(style, row.changeTime, change) } else { change() }
    if style.reduceMotion { _ = follow(0) }
    wake()
  }

  func rowNeedsTicks() { wake() }

  private var turns = 0

  /// What comes into sight in one turn of the loop is asked for together, and once.
  func want(_ files: [String]) {
    let new = files.filter { asked.insert($0).inserted }
    guard !new.isEmpty else { return }
    wanted += new
    guard wanted.count == new.count else { return }
    DispatchQueue.main.async { [weak self] in
      guard let self else { return }
      let all = self.wanted
      self.wanted = []
      self.onPictures(["files": all])
    }
  }

  func openFile(uri: String, name: String, file: String) {
    guard let url = URL(string: uri), url.isFileURL, preview?.isUp != true else { return }
    let from = list.rows.lazy.compactMap { ($0 as? MineRow)?.thumbnail(file) }.first ?? pane.thumbnail(file)
    let made = Preview(url: url, title: name, from: from)
    made.done = { [weak self, weak made] in if self?.preview === made { self?.preview = nil } }
    preview = made
    pane.field.resignFirstResponder()
    made.present(over: window?.rootViewController)
  }

  /// The upper edge of the message stays where it is while it grows; when it is
  /// cut again and that edge is above the screen, it comes into view.
  func turn(_ row: MineRow) {
    guard let before = list.frame(of: row) else { return }
    let opens = !row.isOpen
    let top = before.minY - list.contentInset.top
    // Over more than a screen there is no way to show, only another page.
    let far = !opens && list.contentOffset.y - top > list.bounds.height
    // A finger that still moves the page would take the movement along.
    if list.isDecelerating { list.setContentOffset(list.contentOffset, animated: false) }
    let moves = window != nil && !far && !style.reduceMotion
    if !moves { dissolve() }
    // What grows is not the end: the page does not go after it.
    list.pinned = false
    row.begin(opens)
    let change = {
      let now = self.list.contentOffset.y
      self.list.changed(row) { opens ? now : max(min(now, top, self.list.endOffset), -self.list.contentInset.top) }
      row.place()
    }
    turns += 1
    let nth = turns
    let settle = { [weak self, weak row] in
      guard let self, nth == self.turns else { return }
      row?.settle()
      self.list.keeps = false
    }
    if moves {
      list.keeps = true
      Motion.spring(style, 0.46, change) { _ in settle() }
    } else {
      UIView.performWithoutAnimation(change)
      settle()
    }
    list.pinned = list.distanceToEnd < 24
    if list.pinned { below.news = false }
    placeBelow()
    below.show(!list.pinned && list.distanceToEnd > 160)
    wake()
    if UIAccessibility.isVoiceOverRunning { UIAccessibility.post(notification: .layoutChanged, argument: row.lifted) }
  }

  func send(_ name: String, _ payload: JSON) {
    switch name {
    case "onAnswer": onAnswer(payload)
    case "onAction": onAction(payload)
    case "onLink": onLink(payload)
    case "onRetry": onRetry(payload)
    case "onFile": onFile(payload)
    default: break
    }
  }

  func bringIntoView(_ row: Row, _ area: CGRect) {
    wantedArea = (row, area)
    guard let frame = list.frame(of: row) else { return }
    let wanted = area.offsetBy(dx: 0, dy: frame.minY)
    let bottom = list.bounds.maxY - list.contentInset.bottom
    guard wanted.maxY > bottom || wanted.minY < list.bounds.minY + list.contentInset.top else { return }
    list.pinned = false
    let offset = min(max(wanted.maxY - list.bounds.height + list.contentInset.bottom, -list.contentInset.top), list.endOffset)
    Motion.move(style, 0.4) { self.list.contentOffset.y = offset }
  }

  func stepCame() { if list.rows.last is WorkRow { moon.orbit() } }

  func wordsCame() { moon.brighten() }

  func answerArrived(_ row: Row) {
    Haptic.arrival()
    showPresence()
    if UIAccessibility.isVoiceOverRunning {
      UIAccessibility.post(notification: .announcement, argument: row.plain)
      UIAccessibility.post(notification: .layoutChanged, argument: nil)
    }
  }

  func menu(for row: Row) -> UIMenu? {
    let text = selection.row === row && !selection.text.isEmpty ? selection.text : row.plain
    guard !text.isEmpty else { return nil }
    func word(_ key: String) -> String { Reader.string(words[key]) }
    var actions = [
      UIAction(title: word("copy"), image: UIImage(systemName: "square.on.square")) { _ in UIPasteboard.general.string = text },
      UIAction(title: word("share"), image: UIImage(systemName: "square.and.arrow.up")) { [weak self, weak row] _ in
        self?.share(text, from: row?.view)
      },
    ]
    if pane.enabled {
      actions.append(
        UIAction(title: word("quote"), image: UIImage(systemName: "text.quote")) { [weak self] _ in self?.quote(text) })
    }
    return UIMenu(children: actions)
  }

  private func share(_ text: String, from view: UIView?) {
    var top = window?.rootViewController
    while let next = top?.presentedViewController { top = next }
    let sheet = UIActivityViewController(activityItems: [text], applicationActivities: nil)
    sheet.popoverPresentationController?.sourceView = view ?? self
    sheet.popoverPresentationController?.sourceRect = (view ?? self).bounds
    top?.present(sheet, animated: true)
  }

  private func quote(_ text: String) {
    let quoted = text.split(separator: "\n", omittingEmptySubsequences: false).map { "> \($0)" }.joined(separator: "\n")
    let before = pane.field.text ?? ""
    let all = (before.isEmpty ? "" : before + "\n") + quoted + "\n\n"
    pane.set(all)
    note(draft: all)
    focusField()
  }
}

// MARK: - A text on its way from the field to its place

/// The words lift off where they were written and become the bubble. The place
/// they go to moves as well, because the page makes room; so each frame aims
/// anew.
@MainActor
private final class Flight {
  let gap: CGFloat
  var moon: CGPoint
  let size: CGFloat
  private let row: MineRow
  private let bubble: BubbleView
  private let before: TextCanvas
  private let from: CGPoint
  private var time = 0.0

  init(row: MineRow, bubble: BubbleView, before: TextCanvas, from: CGPoint, gap: CGFloat, moon: CGPoint, size: CGFloat) {
    self.row = row
    self.bubble = bubble
    self.before = before
    self.from = from
    self.gap = gap
    self.moon = moon
    self.size = size
    bubble.isUserInteractionEnabled = false
    bubble.frame.origin = from
    bubble.ground.alpha = 0
    bubble.text.alpha = 0
    bubble.button?.alpha = 0
    bubble.files?.alpha = 0
  }

  func advance(_ dt: CFTimeInterval) -> CGFloat {
    // A busy moment makes the way longer; it never skips the beginning, which
    // is most of it.
    time += min(dt, 1.0 / 40)
    return SendCurve.at(time / SendCurve.time)
  }

  /// From the middle of an empty chat the figure has a longer way.
  var moonPart: CGFloat { SendCurve.at(time / (size > KarmaxChatView.small + 1 ? 0.48 : SendCurve.time)) }

  func place(_ part: CGFloat, in chat: UIView, list: ListView) {
    guard let frame = list.frame(of: row) else { return }
    let goal = list.convert(CGPoint(x: row.bubbleFrame.minX, y: frame.minY + row.bubbleFrame.minY), to: chat)
    bubble.frame.origin = CGPoint(x: from.x + (goal.x - from.x) * part, y: from.y + (goal.y - from.y) * part)
    bubble.ground.alpha = part
    bubble.ground.transform = CGAffineTransform(scaleX: 1.04 - 0.04 * part, y: 1.1 - 0.1 * part)
    let ink = SendCurve.at(time / (SendCurve.time * 0.6))
    bubble.text.alpha = ink
    bubble.button?.alpha = part
    bubble.files?.alpha = part
    before.alpha = 1 - ink
  }

  func end() {
    row.hidden = false
    bubble.removeFromSuperview()
  }
}

// MARK: - A mouse, a trackpad, and what is dropped

extension KarmaxChatView: UIDropInteractionDelegate {
  private func took(_ files: [Intake.Taken]) {
    onPaste(["files": files.map { ["uri": $0.uri, "name": $0.name, "type": $0.type] }])
  }

  func dropInteraction(_ interaction: UIDropInteraction, canHandle session: UIDropSession) -> Bool {
    pane.enabled && pane.field.takesFiles && session.items.contains { Intake.kind(of: $0.itemProvider) != nil }
  }

  func dropInteraction(_ interaction: UIDropInteraction, sessionDidUpdate session: UIDropSession) -> UIDropProposal {
    UIDropProposal(operation: .copy)
  }

  func dropInteraction(_ interaction: UIDropInteraction, performDrop session: UIDropSession) {
    Intake.take(session.items.map(\.itemProvider)) { [weak self] in self?.took($0) }
  }

  private func listenToTheMouse() {
    let mouse = [NSNumber(value: UITouch.TouchType.indirectPointer.rawValue)]
    let drag = UIPanGestureRecognizer(target: self, action: #selector(dragged(_:)))
    drag.allowedTouchTypes = mouse
    drag.maximumNumberOfTouches = 1
    list.addGestureRecognizer(drag)
    let twice = UITapGestureRecognizer(target: self, action: #selector(pressedTwice(_:)))
    twice.allowedTouchTypes = mouse
    twice.numberOfTapsRequired = 2
    twice.cancelsTouchesInView = false
    list.addGestureRecognizer(twice)
  }

  private var markColour: UIColor { style.palette.accent.withAlphaComponent(0.24) }

  @objc private func dragged(_ drag: UIPanGestureRecognizer) {
    let now = drag.location(in: list)
    if drag.state == .began {
      // Where it was pressed, and not where it was seen to move.
      let moved = drag.translation(in: list)
      let from = CGPoint(x: now.x - moved.x, y: now.y - moved.y)
      guard let row = list.row(at: from), let view = row.view, selection.begin(row, at: list.convert(from, to: view)) else { return }
    }
    guard drag.state == .began || drag.state == .changed, let view = selection.row?.view else { return }
    selection.drag(to: list.convert(now, to: view), colour: markColour)
    if !selection.text.isEmpty { holdKeys() }
  }

  @objc private func pressedTwice(_ tap: UITapGestureRecognizer) {
    let at = tap.location(in: list)
    // The tap that takes a mark away is told of the same press, and must be first.
    DispatchQueue.main.async { [weak self] in
      guard let self, let row = self.list.row(at: at), let view = row.view else { return }
      self.selection.word(row, at: self.list.convert(at, to: view), colour: self.markColour)
      if !self.selection.text.isEmpty { self.holdKeys() }
    }
  }

  /// Cmd+C comes here from the field below too, which has nothing marked itself.
  private func holdKeys() {
    if !pane.field.isFirstResponder { becomeFirstResponder() }
  }

  override var canBecomeFirstResponder: Bool { !selection.text.isEmpty }

  override func canPerformAction(_ action: Selector, withSender sender: Any?) -> Bool {
    if action == #selector(copy(_:)) { return !selection.text.isEmpty }
    return super.canPerformAction(action, withSender: sender)
  }

  override func copy(_ sender: Any?) {
    if !selection.text.isEmpty { UIPasteboard.general.string = selection.text }
  }
}
