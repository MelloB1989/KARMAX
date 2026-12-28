import Foundation

// The conversation as plain values. Nothing here knows UIKit, so it can be
// checked on any machine that has a Swift compiler.

typealias JSON = [String: Any]

enum Tone: String { case plain, waiting, broken }

struct Span: Equatable {
  struct Chip: Equatable {
    var title: String
    /// nil: a link to something that has no way to go.
    var progress: Double?
    var tone = Tone.plain
  }

  var text: String
  var bold = false
  var italic = false
  var code = false
  var strike = false
  var href: String?
  var chip: Chip?
}

struct ListItem: Equatable {
  var spans: [Span]
  var depth: Int
  /// The number or sign to draw, counted by the parser.
  var marker: String
  var checked: Bool?
}

indirect enum Block: Equatable {
  case heading(level: Int, spans: [Span])
  case text([Span])
  case list([ListItem])
  case code(language: String?, text: String)
  case quote([Block])
  case table(align: [String], head: [[Span]], rows: [[[Span]]])
  case rule
}

struct WorkStep: Equatable {
  enum State: String { case running, done, failed }
  var label: String
  var detail: String?
  var state: State
}

struct Answer: Equatable {
  var choices: [String]
  var text: String?

  var words: [String] { choices + (text.map { $0.isEmpty ? [] : [$0] } ?? []) }
  var json: JSON { text.map { ["choices": choices, "text": $0] } ?? ["choices": choices] }
}

struct Question: Equatable {
  struct Option: Equatable {
    var label: String
    var about: String?
  }

  var header: String
  var text: String
  var multi: Bool
  var options: [Option]
  var own: Bool
}

struct CardPart: Equatable {
  enum Kind: String { case text, before, after, facts, link }
  var kind: Kind
  /// The label of a before or after, the title of a link.
  var label: String?
  var text: String
  var facts: [[String]]
  var url: String?
}

struct CardAction: Equatable {
  var id: String
  var label: String
  var main: Bool
}

struct Item: Equatable {
  enum SendState: String { case sending, waiting, sent, failed }
  enum CardState: String { case busy, done, failed }
  enum QuestionState: String { case busy, closed }

  enum Content: Equatable {
    /// `theirs`: another person than the reader wrote it.
    case mine(text: String, author: String?, state: SendState, files: [ChatFile] = [], theirs: Bool = false)
    case answer(blocks: [Block], done: Bool, plain: String)
    case work(steps: [WorkStep], since: Double, seconds: Double?)
    case question([Question], answered: [Answer]?, state: QuestionState?)
    case card(change: Bool, title: String, detail: String?, parts: [CardPart], actions: [CardAction], state: CardState?, note: String?)
    case notice(text: String, tone: Tone, action: CardAction?)
    case day(String)
  }

  var id: String
  var at: Double
  var content: Content
}

// MARK: - Reading what JavaScript sends

/// Reading is forgiving: a field that is missing or of the wrong kind becomes
/// its empty value, and an item of an unknown kind is left out. A chat must
/// not go blank because one message is newer than the app.
enum Reader {
  static func item(_ j: JSON) -> Item? {
    guard let id = j["id"] as? String, let kind = j["kind"] as? String else { return nil }
    let content: Item.Content
    switch kind {
    case "mine":
      // A pasted log can be long: what is asked of it later is asked of its bytes, at once.
      var words = string(j["text"])
      words.makeContiguousUTF8()
      content = .mine(
        text: words, author: j["author"] as? String,
        state: Item.SendState(rawValue: string(j["state"])) ?? .sent, files: files(j["files"]), theirs: bool(j["theirs"]))
    case "answer":
      content = .answer(blocks: blocks(j["blocks"]), done: bool(j["done"]), plain: string(j["plain"]))
    case "work":
      content = .work(
        steps: list(j["steps"]).map {
          WorkStep(
            label: string($0["label"]), detail: $0["detail"] as? String,
            state: WorkStep.State(rawValue: string($0["state"])) ?? .done)
        }, since: time(j["since"]), seconds: number(j["seconds"]))
    case "question":
      content = .question(list(j["questions"]).map(question), answered: answers(j["answered"]),
        state: Item.QuestionState(rawValue: string(j["state"])))
    case "card":
      content = .card(
        change: string(j["tone"]) == "change", title: string(j["title"]),
        detail: j["detail"] as? String, parts: list(j["parts"]).compactMap(part), actions: list(j["actions"]).map(action),
        state: Item.CardState(rawValue: string(j["state"])), note: j["note"] as? String)
    case "notice":
      content = .notice(
        text: string(j["text"]), tone: Tone(rawValue: string(j["tone"])) ?? .plain, action: (j["action"] as? JSON).map(action))
    case "day":
      content = .day(string(j["text"]))
    default:
      return nil
    }
    return Item(id: id, at: time(j["at"]), content: content)
  }

  static func blocks(_ raw: Any?) -> [Block] { list(raw).compactMap(block) }

  static func block(_ j: JSON) -> Block? {
    switch string(j["type"]) {
    case "heading": return .heading(level: Int(number(j["level"]) ?? 2), spans: spans(j["spans"]))
    case "text": return .text(spans(j["spans"]))
    case "list":
      return .list(
        list(j["items"]).map { raw in
          ListItem(
            spans: spans(raw["spans"]), depth: min(max(Int(number(raw["depth"]) ?? 0), 0), 5),
            marker: raw["marker"] as? String ?? "•", checked: raw["checked"] as? Bool)
        })
    case "code":
      return .code(language: j["lang"] as? String, text: string(j["text"]))
    case "quote":
      return .quote(blocks(j["blocks"]))
    case "table":
      let head: [[Span]] = cells(j["head"])
      let rows: [[[Span]]] = (j["rows"] as? [Any] ?? []).map { cells($0) }
      return .table(align: (j["align"] as? [Any] ?? []).map(string), head: head, rows: rows)
    case "rule": return .rule
    default: return nil
    }
  }

  private static func cells(_ raw: Any?) -> [[Span]] {
    (raw as? [Any] ?? []).map { (cell: Any) -> [Span] in spans(cell) }
  }

  static func spans(_ raw: Any?) -> [Span] {
    if let text = raw as? String { return [Span(text: text)] }
    return list(raw).map { j in
      var span = Span(text: string(j["text"]))
      span.bold = bool(j["bold"])
      span.italic = bool(j["italic"])
      span.code = bool(j["code"])
      span.strike = bool(j["strike"])
      span.href = j["href"] as? String
      if let chip = j["chip"] as? JSON {
        span.chip = .init(title: string(chip["title"]), progress: number(chip["progress"]),
          tone: Tone(rawValue: string(chip["tone"])) ?? .plain)
        if span.text.isEmpty { span.text = string(chip["title"]) }
      }
      return span
    }
  }

  private static func question(_ j: JSON) -> Question {
    Question(
      header: string(j["header"]), text: string(j["text"]), multi: bool(j["multi"]),
      options: list(j["options"]).map { .init(label: string($0["label"]), about: $0["about"] as? String) },
      own: bool(j["own"]))
  }

  private static func part(_ j: JSON) -> CardPart? {
    guard let kind = CardPart.Kind(rawValue: string(j["as"])) else { return nil }
    let facts = list(j["facts"]).map { [string($0["label"]), string($0["value"])] }
    let label = (kind == .link ? j["title"] : j["label"]) as? String
    return CardPart(
      kind: kind, label: label, text: string(kind == .link ? j["detail"] : j["text"]), facts: facts,
      url: j["href"] as? String)
  }

  static func action(_ j: JSON) -> CardAction {
    CardAction(id: string(j["id"]), label: string(j["label"]), main: bool(j["main"]))
  }

  private static func answers(_ raw: Any?) -> [Answer]? {
    guard raw is [Any] else { return nil }
    return list(raw).map { Answer(choices: ($0["choices"] as? [Any] ?? []).map(string), text: $0["text"] as? String) }
  }

  static func parse(_ text: String) -> Any? { try? JSONSerialization.jsonObject(with: Data(text.utf8)) }

  private static func list(_ raw: Any?) -> [JSON] { (raw as? [Any] ?? []).compactMap { $0 as? JSON } }
  static func string(_ raw: Any?) -> String { raw as? String ?? "" }
  static func bool(_ raw: Any?) -> Bool { raw as? Bool ?? (raw as? NSNumber)?.boolValue ?? false }
  static func number(_ raw: Any?) -> Double? {
    let value = (raw as? NSNumber)?.doubleValue ?? raw as? Double ?? (raw as? Int).map(Double.init)
    return value.flatMap { $0.isFinite ? $0 : nil }
  }
  /// Milliseconds since 1970.
  static func time(_ raw: Any?) -> Double { number(raw) ?? 0 }
}

/// What may be switched for the answers to come.
struct Choice: Equatable {
  struct Option: Equatable {
    var id: String
    var label: String
    var note: String?
  }

  var id: String
  var label: String
  var value: String?
  var options: [Option]

  static func read(_ raw: Any?) -> [Choice] {
    (raw as? [Any] ?? []).compactMap { $0 as? JSON }.map { j in
      Choice(
        id: Reader.string(j["id"]), label: Reader.string(j["label"]), value: j["value"] as? String,
        options: (j["options"] as? [Any] ?? []).compactMap { $0 as? JSON }.map {
          Option(id: Reader.string($0["id"]), label: Reader.string($0["label"]), note: $0["note"] as? String)
        })
    }.filter { !$0.options.isEmpty }
  }

  /// "Opus, high": the labels of what is in force. With nothing in force, what
  /// there is to choose.
  static func summary(_ choices: [Choice]) -> String {
    let chosen = choices.compactMap { choice in choice.options.first { $0.id == choice.value }?.label }
    return (chosen.isEmpty ? choices.map(\.label) : chosen).joined(separator: ", ")
  }
}

// MARK: - Clean text, for copying and for VoiceOver

extension Array where Element == Span {
  var plain: String { map { $0.chip?.title ?? $0.text }.joined() }
}

extension Block {
  var plain: String {
    switch self {
    case .heading(_, let spans), .text(let spans): return spans.plain
    case .list(let items):
      return items.map { item in
        let mark = item.checked.map { $0 ? "☑ " : "☐ " } ?? item.marker + " "
        return String(repeating: "  ", count: item.depth) + mark + item.spans.plain
      }.joined(separator: "\n")
    case .code(_, let text): return text
    case .quote(let blocks): return blocks.plain
    case .table(_, let head, let rows):
      return ([head] + rows).filter { !$0.isEmpty }.map { $0.map(\.plain).joined(separator: "\t") }
        .joined(separator: "\n")
    case .rule: return ""
    }
  }
}

extension Array where Element == Block {
  var plain: String { map(\.plain).filter { !$0.isEmpty }.joined(separator: "\n\n") }
}
