import UIKit

/// The agent asks: options as large rows, more than one where that is allowed,
/// own words. Once answered it folds to what was chosen.
@MainActor
final class QuestionRow: BoxRow {
  private struct Line {
    var box: TextBox
    var at: CGPoint
  }

  private struct Choice {
    var question: Int
    var option: Int
    var frame: CGRect
  }

  private var chosen: [Set<Int>] = []
  private var own: [String] = []
  private var lines: [Line] = []
  private var choices: [Choice] = []
  private var fields: [(question: Int, frame: CGRect)] = []
  private var checks: [CGRect] = []
  private var button: CGRect?
  private var fieldHeights: [Int: CGFloat] = [:]
  private struct Writer { weak var field: Field? }
  private var writers: [Int: Writer] = [:]
  private weak var send: WordButton?
  private var optionViews: [(question: Int, option: Int, view: OptionView)] = []
  private var sent = false
  private var fresh = false
  /// The lines that hold an answer, and their views.
  private var answerLines: [Int: Int] = [:]
  private var answers: [(question: Int, canvas: TextCanvas)] = []

  private var parts: (questions: [Question], answered: [Answer]?, state: Item.QuestionState?) {
    guard case .question(let questions, let answered, let state) = item.content else { return ([], nil, nil) }
    return (questions, answered, state)
  }

  private var folded: Bool { parts.answered != nil || parts.state == .closed }
  private var pad: CGFloat { folded ? 0 : 20 }

  override init(_ item: Item, host: RowHost) {
    super.init(item, host: host)
    prepare()
  }

  private func prepare() {
    let count = parts.questions.count
    if chosen.count != count {
      chosen = Array(repeating: [], count: count)
      own = Array(repeating: "", count: count)
    }
  }

  override var plain: String {
    parts.questions.enumerated().map { index, question in
      let answer = parts.answered.flatMap { index < $0.count ? $0[index].words.joined(separator: ", ") : nil }
      return [question.text, answer].compactMap { $0 }.joined(separator: "\n")
    }.joined(separator: "\n\n")
  }

  override var changeTime: TimeInterval { folded ? 0.38 : 0.42 }

  override func arrive() {
    guard !folded else { return super.arrive() }
    rise()
    for (index, entry) in optionViews.enumerated() {
      let view = entry.view
      view.alpha = 0
      if !style.reduceMotion { view.transform = CGAffineTransform(translationX: 0, y: 14) }
      Motion.spring(style, 0.34, delay: 0.12 + 0.04 * Double(index)) {
        view.alpha = 1
        view.transform = .identity
      }
    }
  }

  /// Where the words of each answer stand before the card folds; nil where
  /// there is more than one place.
  private func places() -> [CGPoint?] {
    parts.questions.indices.map { question in
      if chosen[question].count == 1, own[question].isEmpty {
        return optionViews.first { $0.question == question && $0.option == chosen[question].first }.map { entry in
          CGPoint(x: entry.view.frame.minX + entry.view.words.x, y: entry.view.frame.minY + entry.view.words.y)
        }
      }
      guard chosen[question].isEmpty, let frame = fields.first(where: { $0.question == question })?.frame else { return nil }
      return CGPoint(x: frame.minX + 14, y: frame.minY + style.space(10))
    }
  }

  /// The chosen words go from there to their line.
  private func travel(from places: [CGPoint?]) {
    guard !style.reduceMotion, let ground, let content else { return }
    for (index, canvas) in answers {
      guard index < places.count, let from = places[index] else { continue }
      let to = canvas.frame.origin
      // Above what fades in, so that they never fade themselves.
      ground.addSubview(canvas)
      canvas.transform = CGAffineTransform(translationX: from.x - to.x, y: from.y - to.y)
      Motion.spring(style, 0.42) { canvas.transform = .identity } done: { [weak content, weak canvas] _ in
        if let content, let canvas, canvas.superview != nil { content.addSubview(canvas) }
      }
    }
  }

  override func changed(from old: Item) {
    let places = view == nil ? [] : self.places()
    let wasOpen = !optionViews.isEmpty || !fields.isEmpty
    prepare()
    if parts.state != .busy, parts.answered == nil { sent = false }
    if case .question(_, let before, _) = old.content { fresh = before == nil && parts.answered != nil }
    refresh(animated: true)
    if fresh, wasOpen { travel(from: places) }
    fresh = false
  }

  override func reset() { lines = [] }

  /// Puts the caret back where it is now, once the row has been made anew.
  var focused: (() -> Void)? {
    guard let (question, field) = writers.first(where: { $0.value.field?.isFirstResponder ?? false })
      .map({ ($0.key, $0.value.field) }), let place = field?.selectedRange
    else { return nil }
    return { [weak self] in
      guard let field = self?.writers[question]?.field, field.window != nil else { return }
      field.becomeFirstResponder()
      field.selectedRange = place
    }
  }

  override func dress(_ ground: UIView) {
    // Folded it has no ground, and its words begin at the edge: a round corner would cut them.
    let radius = folded ? 0 : style.radius.card
    ground.layer.cornerCurve = .continuous
    // While it grows, what is new at its end comes out from behind the edge.
    ground.clipsToBounds = true
    let colour = folded ? style.palette.raised.withAlphaComponent(0) : style.palette.raised
    if ground.window == nil {
      ground.backgroundColor = colour
      ground.layer.cornerRadius = radius
    } else {
      UIView.animate(withDuration: 0.3, delay: 0, options: [.allowUserInteraction]) {
        ground.backgroundColor = colour
        ground.layer.cornerRadius = radius
      }
    }
  }

  override func layout(_ width: CGFloat) -> CGFloat {
    let inner = width - gutter * 2 - pad * 2
    lines = []
    choices = []
    fields = []
    checks = []
    button = nil
    answerLines = [:]
    var y = pad
    func add(_ text: String, _ role: Style.Role, _ colour: UIColor, x: CGFloat = 0, gap: CGFloat = 0) {
      guard !text.isEmpty else { return }
      let box = TextBox(Typeset.plain(text, role, colour: colour, style: style), width: inner - x)
      y += gap
      lines.append(Line(box: box, at: CGPoint(x: pad + x, y: y)))
      y += box.size.height
    }
    if folded {
      for (index, question) in parts.questions.enumerated() {
        if index > 0 { y += style.space(8) }
        let side = parts.answered == nil ? 0 : style.space(24)
        if side > 0 { checks.append(CGRect(x: pad, y: y, width: side - 6, height: style.line(.body))) }
        add(question.text, .small, style.palette.muted, x: side)
        if let answers = parts.answered, index < answers.count {
          answerLines[lines.count] = index
          add(answers[index].words.joined(separator: ", "), .medium, style.palette.text, x: side)
        } else {
          add(Reader.string(words["closed"]), .small, style.palette.muted)
        }
      }
      return y
    }
    for (index, question) in parts.questions.enumerated() {
      if index > 0 { y += style.space(16) }
      add(question.header, .small, style.palette.muted)
      add(question.text, .title3, style.palette.text, gap: question.header.isEmpty ? 0 : 4)
      y += style.space(12)
      for option in question.options.indices {
        let height = OptionView.height(question.options[option], width: inner + 16, style: style)
        choices.append(Choice(question: index, option: option, frame: CGRect(x: pad - 8, y: y, width: inner + 16, height: height)))
        y += height + 6
      }
      if question.own {
        let height = (fieldHeights[index] ?? style.line(.tight)) + style.space(20)
        fields.append((index, CGRect(x: pad - 8, y: y, width: inner + 16, height: height)))
        y += height + 6
      }
      y -= 6
    }
    guard complete || sent || parts.state == .busy else { return y + pad }
    y += style.space(16)
    let height = WordButton(Reader.string(words["answer"]), main: true, style: style).sizeThatFits(CGSize(width: inner + 8, height: 1000)).height
    button = CGRect(x: pad - 4, y: y, width: inner + 8, height: height)
    return y + height + pad - 4
  }

  override func estimate(_ width: CGFloat) -> CGFloat {
    folded ? style.space(80) : CGFloat(parts.questions.reduce(0) { $0 + $1.options.count + 2 }) * style.space(56)
  }

  override func build(on content: UIView) {
    answers = []
    for (index, line) in lines.enumerated() {
      let canvas = line.box.put(in: content, x: line.at.x, y: line.at.y)
      if let question = answerLines[index] { answers.append((question, canvas)) }
      canvas.isAccessibilityElement = true
      canvas.accessibilityLabel = line.box.layout.text.string
    }
    for frame in checks {
      let side = style.space(14)
      let tick = Tick(side: side, colour: style.palette.muted)
      tick.center = CGPoint(x: frame.minX + side / 2, y: frame.midY)
      if fresh {
        tick.turn(style.palette.done, after: 0, 0.01)
        tick.turn(style.palette.muted, after: 0.9, 0.7)
        tick.draw(after: 0.2)
      }
      content.addSubview(tick)
    }
    optionViews = []
    for choice in choices {
      let question = parts.questions[choice.question]
      let view = OptionView(question.options[choice.option], multi: question.multi, style: style, frame: choice.frame)
      view.set(chosen[choice.question].contains(choice.option), animated: false)
      view.onTap = { [weak self] in self?.choose(choice.question, choice.option) }
      content.addSubview(view)
      optionViews.append((choice.question, choice.option, view))
    }
    for (question, frame) in fields { content.addSubview(makeField(question, frame)) }
    if let button {
      content.addSubview(makeSend(button))
    }
  }

  private func makeField(_ question: Int, _ frame: CGRect) -> UIView {
    let ground = UIView(frame: frame)
    ground.backgroundColor = style.palette.surface
    ground.layer.cornerRadius = max(style.radius.card - 8, 0)
    ground.layer.cornerCurve = .continuous
    let field = Field()
    field.maxLines = 5
    field.apply(style, hint: Reader.string(words["ownWords"]))
    field.set(own[question])
    let inset = style.space(10)
    field.frame = ground.bounds.insetBy(dx: 14, dy: inset)
    field.autoresizingMask = [.flexibleWidth, .flexibleHeight]
    ground.addSubview(field)
    writers[question] = Writer(field: field)
    field.onFocus = { [weak self] on in
      guard let self, on else { return }
      self.bringIntoView(question)
    }
    field.onChange = { [weak self, weak field, weak ground] in
      guard let self, let field, let ground else { return }
      self.own[question] = field.text
      if !self.parts.questions[question].multi, !field.text.isEmpty { self.chosen[question] = [] }
      self.show()
      self.offer(ground)
      let wanted = field.wanted(field.bounds.width)
      if abs(wanted - (self.fieldHeights[question] ?? self.style.line(.tight))) > 1 {
        self.fieldHeights[question] = wanted
        self.moved(ground, question)
      }
    }
    return ground
  }

  /// The field has grown by a line: what is below it moves, nothing is rebuilt.
  private func moved(_ ground: UIView, _ question: Int) {
    let before = button
    setHeight(layout(width))
    guard let place = fields.first(where: { $0.question == question })?.frame, let content = ground.superview else { return }
    let shift = (button?.minY ?? 0) - (before?.minY ?? 0)
    let below = content.subviews.filter { $0 !== ground && $0.frame.minY > ground.frame.minY }
    Motion.move(style, 0.3) {
      ground.frame = place
      below.forEach { $0.frame.origin.y += shift }
    }
    host.rowChanged(self, animated: true)
    bringIntoView(question)
  }

  private func bringIntoView(_ question: Int) {
    guard let frame = fields.first(where: { $0.question == question })?.frame else { return }
    let end = button.map { frame.union($0) } ?? frame
    host.bringIntoView(self, end.offsetBy(dx: gutter, dy: 0).insetBy(dx: 0, dy: -12))
  }

  private var complete: Bool {
    parts.questions.indices.allSatisfy { !chosen[$0].isEmpty || !own[$0].trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }
  }

  private func choose(_ question: Int, _ option: Int) {
    guard !sent, parts.state != .busy else { return }
    if parts.questions[question].multi {
      chosen[question].formSymmetricDifference([option])
    } else {
      chosen[question] = chosen[question] == [option] ? [] : [option]
    }
    show()
    if let content = optionViews.first?.view.superview?.subviews.first { offer(content) }
  }

  private func show() {
    for entry in optionViews { entry.view.set(chosen[entry.question].contains(entry.option), animated: true) }
  }

  /// The button is there as soon as there is an answer, and goes without one.
  private func offer(_ sibling: UIView) {
    guard let content = sibling.superview, complete != (send != nil) else { return }
    setHeight(layout(width))
    if let button {
      let view = makeSend(button)
      view.alpha = 0
      if !style.reduceMotion { view.transform = CGAffineTransform(translationX: 0, y: 10) }
      content.addSubview(view)
      Motion.spring(style, 0.36, damping: 0.95) {
        view.alpha = 1
        view.transform = .identity
      }
    } else if let old = send {
      send = nil
      UIView.animate(withDuration: 0.15, delay: 0, options: []) { old.alpha = 0 } completion: { _ in old.removeFromSuperview() }
    }
    host.rowChanged(self, animated: true)
  }

  private func makeSend(_ frame: CGRect) -> WordButton {
    let view = WordButton(Reader.string(words["answer"]), main: true, style: style)
    view.frame = frame
    view.onTap = { [weak self] in self?.answer() }
    view.busy = sent || parts.state == .busy
    send = view
    return view
  }

  private func answer() {
    guard complete, !sent else { return }
    sent = true
    send?.busy = true
    view?.endEditing(true)
    Haptic.send()
    let answers = parts.questions.enumerated().map { index, question -> JSON in
      let text = own[index].trimmingCharacters(in: .whitespacesAndNewlines)
      return Answer(choices: chosen[index].sorted().map { question.options[$0].label }, text: text.isEmpty ? nil : text).json
    }
    host.send("onAnswer", ["question": item.id, "answers": answers])
  }
}

/// One option: a large row that takes on light when it is chosen.
@MainActor
private final class OptionView: PressControl {
  private let style: Style
  private let mark = UIView()
  private let hook = UIImageView()
  private var plain: [TextCanvas] = []
  private var lit: [TextCanvas] = []
  private var on = false
  /// The light that fills it, and what keeps it within the corners.
  private let pool = UIView()
  private let drop = UIView()
  /// Where its label begins.
  private(set) var words = CGPoint.zero

  private static func texts(_ option: Question.Option, width: CGFloat, style: Style, lit: Bool) -> [TextBox] {
    let room = width - 14 * 2 - 20 - 14
    let ink = lit ? style.palette.onAdded : style.palette.text
    let quiet = lit ? style.palette.onAdded.withAlphaComponent(0.8) : style.palette.muted
    var out = [TextBox(Typeset.plain(option.label, .tightMedium, colour: ink, style: style), width: room)]
    if let about = option.about, !about.isEmpty { out.append(TextBox(Typeset.plain(about, .small, colour: quiet, style: style), width: room)) }
    return out
  }

  static func height(_ option: Question.Option, width: CGFloat, style: Style) -> CGFloat {
    max(texts(option, width: width, style: style, lit: false).reduce(0) { $0 + $1.size.height } + style.space(20), 52)
  }

  init(_ option: Question.Option, multi: Bool, style: Style, frame: CGRect) {
    self.style = style
    super.init(frame: frame)
    pressScale = 0.985
    layer.cornerRadius = max(style.radius.card - 8, 0)
    layer.cornerCurve = .continuous
    pool.frame = bounds
    pool.isUserInteractionEnabled = false
    pool.layer.cornerRadius = layer.cornerRadius
    pool.layer.cornerCurve = .continuous
    pool.clipsToBounds = true
    drop.backgroundColor = style.palette.added
    pool.addSubview(drop)
    addSubview(pool)
    for isLit in [false, true] {
      let boxes = OptionView.texts(option, width: frame.width, style: style, lit: isLit)
      var y = ((frame.height - boxes.reduce(0) { $0 + $1.size.height }) / 2).rounded()
      words = CGPoint(x: 14 + 20 + 14, y: y)
      for box in boxes {
        let canvas = box.put(in: self, x: 14 + 20 + 14, y: y)
        if isLit { lit.append(canvas) } else { plain.append(canvas) }
        y += box.size.height
      }
    }
    mark.frame = CGRect(x: 14, y: ((frame.height - 20) / 2).rounded(), width: 20, height: 20)
    mark.layer.cornerRadius = multi ? 6 : 10
    mark.layer.cornerCurve = .continuous
    mark.layer.borderColor = style.palette.muted.cgColor
    mark.isUserInteractionEnabled = false
    hook.image = UIImage(systemName: "checkmark", withConfiguration: UIImage.SymbolConfiguration(pointSize: 10, weight: .bold))
    hook.tintColor = style.palette.onAccent
    hook.contentMode = .center
    hook.frame = mark.bounds
    mark.addSubview(hook)
    addSubview(mark)
    accessibilityLabel = [option.label, option.about].compactMap { $0 }.joined(separator: ", ")
  }

  required init?(coder: NSCoder) { nil }

  func set(_ new: Bool, animated: Bool) {
    accessibilityTraits = new ? [.button, .selected] : .button
    if animated, new == on { return }
    on = new
    if new { fill(animated: animated) }
    let change = {
      self.pool.alpha = new ? 1 : 0
      self.mark.backgroundColor = new ? self.style.palette.accent : .clear
      self.mark.layer.borderWidth = new ? 0 : 1.5
      self.plain.forEach { $0.alpha = new ? 0 : 1 }
      self.lit.forEach { $0.alpha = new ? 1 : 0 }
    }
    let spring = { self.hook.transform = new ? .identity : CGAffineTransform(scaleX: 0.01, y: 0.01) }
    guard animated else { change(); return spring() }
    UIView.animate(withDuration: 0.18, delay: 0, options: [.allowUserInteraction, .beginFromCurrentState], animations: change)
    if style.reduceMotion { spring() } else { Motion.spring(style, 0.3, damping: 0.62, spring) }
  }

  /// From the finger outwards; without one, from the middle.
  private func fill(animated: Bool) {
    let at = touched ?? CGPoint(x: bounds.midX, y: bounds.midY)
    let radius = hypot(max(at.x, bounds.width - at.x), max(at.y, bounds.height - at.y)) + 2
    drop.transform = .identity
    drop.frame = CGRect(x: at.x - radius, y: at.y - radius, width: radius * 2, height: radius * 2)
    drop.layer.cornerRadius = radius
    guard animated, !style.reduceMotion else { return }
    drop.transform = CGAffineTransform(scaleX: 0.02, y: 0.02)
    Motion.spring(style, 0.48) { self.drop.transform = .identity }
  }
}
