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
  private weak var send: WordButton?
  private var optionViews: [(question: Int, option: Int, view: OptionView)] = []
  private var sent = false

  private var parts: (questions: [Question], answered: [Answer]?, state: Item.QuestionState?) {
    guard case .question(let questions, let answered, let state) = item.content else { return ([], nil, nil) }
    return (questions, answered, state)
  }

  private var folded: Bool { parts.answered != nil || parts.state == .closed }
  private var pad: CGFloat { 16 }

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

  override func changed(from old: Item) {
    prepare()
    if parts.state != .busy, parts.answered == nil { sent = false }
    refresh(animated: true)
  }

  override func reset() {
    lines = []
    fieldHeights = [:]
  }

  override func dress(_ ground: UIView) {
    ground.backgroundColor = style.palette.surface
    ground.layer.cornerRadius = style.radius.card
    ground.layer.cornerCurve = .continuous
    ground.clipsToBounds = true
  }

  override func layout(_ width: CGFloat) -> CGFloat {
    let inner = width - gutter * 2 - pad * 2
    lines = []
    choices = []
    fields = []
    checks = []
    button = nil
    var y = style.space(16)
    func add(_ text: String, _ role: Style.Role, _ colour: UIColor, x: CGFloat = 0, gap: CGFloat = 0) {
      guard !text.isEmpty else { return }
      let box = TextBox(Typeset.plain(text, role, colour: colour, style: style), width: inner - x)
      y += gap
      lines.append(Line(box: box, at: CGPoint(x: pad + x, y: y)))
      y += box.size.height
    }
    if folded {
      for (index, question) in parts.questions.enumerated() {
        if index > 0 { y += style.space(14) }
        add(question.text, .small, style.palette.muted)
        if let answers = parts.answered, index < answers.count {
          let side = style.space(24)
          checks.append(CGRect(x: pad, y: y + 3, width: side - 6, height: style.line(.body)))
          add(answers[index].words.joined(separator: ", "), .medium, style.palette.text, x: side, gap: 3)
        } else {
          add(Reader.string(words["closed"]), .body, style.palette.muted, gap: 3)
        }
      }
      return y + style.space(16)
    }
    for (index, question) in parts.questions.enumerated() {
      if index > 0 { y += style.space(26) }
      add(question.header, .smallStrong, style.palette.muted)
      add(question.text, .title3, style.palette.text, gap: question.header.isEmpty ? 0 : 3)
      y += style.space(12)
      for option in question.options.indices {
        let height = OptionView.height(question.options[option], width: inner, style: style)
        choices.append(Choice(question: index, option: option, frame: CGRect(x: pad, y: y, width: inner, height: height)))
        y += height + 8
      }
      if question.own {
        let height = (fieldHeights[index] ?? style.line(.body)) + style.space(24)
        fields.append((index, CGRect(x: pad, y: y, width: inner, height: height)))
        y += height + 8
      }
      y -= 8
    }
    y += style.space(16)
    let height = WordButton(Reader.string(words["answer"]), main: true, style: style).sizeThatFits(CGSize(width: inner, height: 1000)).height
    button = CGRect(x: pad, y: y, width: inner, height: height)
    return y + height + pad
  }

  override func estimate(_ width: CGFloat) -> CGFloat {
    folded ? style.space(80) : CGFloat(parts.questions.reduce(0) { $0 + $1.options.count + 2 }) * style.space(56)
  }

  override func build(on content: UIView) {
    for line in lines {
      let canvas = line.box.put(in: content, x: line.at.x, y: line.at.y)
      canvas.isAccessibilityElement = true
      canvas.accessibilityLabel = line.box.layout.text.string
    }
    for frame in checks {
      let sign = UIImageView(frame: frame)
      sign.contentMode = .left
      sign.tintColor = style.palette.accent
      sign.image = UIImage(
        systemName: "checkmark", withConfiguration: UIImage.SymbolConfiguration(pointSize: style.font(.small).pointSize, weight: .semibold))
      content.addSubview(sign)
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
      let view = WordButton(Reader.string(words["answer"]), main: true, style: style)
      view.frame = button
      view.onTap = { [weak self] in self?.answer() }
      view.isEnabled = complete
      view.busy = sent || parts.state == .busy
      content.addSubview(view)
      send = view
    }
  }

  private func makeField(_ question: Int, _ frame: CGRect) -> UIView {
    let ground = UIView(frame: frame)
    ground.backgroundColor = style.palette.raised
    ground.layer.cornerRadius = style.radius.code
    ground.layer.cornerCurve = .continuous
    let field = Field()
    field.maxLines = 5
    field.apply(style, hint: Reader.string(words["ownWords"]))
    field.set(own[question])
    let inset = style.space(12)
    field.frame = ground.bounds.insetBy(dx: 14, dy: inset)
    field.autoresizingMask = [.flexibleWidth, .flexibleHeight]
    ground.addSubview(field)
    field.onFocus = { [weak self] on in
      guard let self, on else { return }
      self.bringIntoView(question)
    }
    field.onChange = { [weak self, weak field, weak ground] in
      guard let self, let field, let ground else { return }
      self.own[question] = field.text
      if !self.parts.questions[question].multi, !field.text.isEmpty { self.chosen[question] = [] }
      self.show()
      let wanted = field.wanted(field.bounds.width)
      if abs(wanted - (self.fieldHeights[question] ?? self.style.line(.body))) > 1 {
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
    Motion.spring(style, 0.3) {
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
  }

  private func show() {
    for entry in optionViews { entry.view.set(chosen[entry.question].contains(entry.option), animated: true) }
    if send?.isEnabled != complete { send?.isEnabled = complete }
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

/// One option: a large row that fills with light when it is chosen.
@MainActor
private final class OptionView: PressControl {
  private let style: Style
  private let mark = UIView()
  private let hook = UIImageView()
  private let multi: Bool
  private var on = false

  private static func texts(_ option: Question.Option, width: CGFloat, style: Style) -> (TextBox, TextBox?) {
    let room = width - 16 - style.space(24) - 28
    let label = TextBox(Typeset.plain(option.label, .medium, style: style), width: room)
    let about = option.about.flatMap { $0.isEmpty ? nil : TextBox(Typeset.plain($0, .small, colour: style.palette.muted, style: style), width: room) }
    return (label, about)
  }

  static func height(_ option: Question.Option, width: CGFloat, style: Style) -> CGFloat {
    let (label, about) = texts(option, width: width, style: style)
    return max(label.size.height + (about.map { $0.size.height + 2 } ?? 0) + style.space(24), 48)
  }

  init(_ option: Question.Option, multi: Bool, style: Style, frame: CGRect) {
    self.style = style
    self.multi = multi
    super.init(frame: frame)
    pressScale = 0.985
    backgroundColor = style.palette.raised
    layer.cornerRadius = style.radius.code
    layer.cornerCurve = .continuous
    let (label, about) = OptionView.texts(option, width: frame.width, style: style)
    let total = label.size.height + (about.map { $0.size.height + 2 } ?? 0)
    let top = ((frame.height - total) / 2).rounded()
    label.put(in: self, x: 16, y: top)
    about?.put(in: self, x: 16, y: top + label.size.height + 2)
    let side = style.space(24)
    mark.frame = CGRect(x: frame.width - side - 14, y: (frame.height - side) / 2, width: side, height: side)
    mark.layer.cornerRadius = multi ? side * 0.32 : side / 2
    mark.layer.cornerCurve = .continuous
    mark.layer.borderWidth = 1.5
    mark.layer.borderColor = style.palette.muted.withAlphaComponent(0.55).cgColor
    mark.isUserInteractionEnabled = false
    hook.image = UIImage(
      systemName: "checkmark", withConfiguration: UIImage.SymbolConfiguration(pointSize: side * 0.5, weight: .bold))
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
    let change = {
      self.backgroundColor = new
        ? self.style.palette.raised.mixed(with: self.style.palette.accent, self.style.isDark ? 0.16 : 0.10) : self.style.palette.raised
      self.mark.backgroundColor = new ? self.style.palette.accent : .clear
      self.mark.layer.borderWidth = new ? 0 : 1.5
      self.hook.alpha = new ? 1 : 0
      self.hook.transform = new || self.style.reduceMotion ? .identity : CGAffineTransform(scaleX: 0.4, y: 0.4)
    }
    if animated { Motion.spring(style, 0.32, damping: 0.7, change) } else { change() }
  }
}
