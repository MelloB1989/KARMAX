import Foundation

// The conversation as plain values. Nothing here knows UIKit, so it can be
// checked on any machine that has a Swift compiler.

typealias JSON = [String: Any]

struct Span: Equatable {
  struct Chip: Equatable {
    var title: String
    var progress: Double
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
  /// The number or bullet this line starts with; nil means a bullet.
  var number: Int?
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

  enum Content: Equatable {
    case mine(text: String, author: String?, state: SendState)
    case answer(blocks: [Block], done: Bool)
    case work(steps: [WorkStep], since: Double, seconds: Double?)
    case question([Question], answered: [[String]]?)
    case card(change: Bool, title: String, parts: [CardPart], actions: [CardAction], state: CardState?, note: String?)
    case notice(text: String, action: CardAction?)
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
  static func items(_ raw: [JSON]) -> [Item] {
    var seen = Set<String>()
    return raw.compactMap(item).filter { seen.insert($0.id).inserted }
  }

  static func item(_ j: JSON) -> Item? {
    guard let id = j["id"] as? String, let kind = j["kind"] as? String else { return nil }
    let content: Item.Content
    switch kind {
    case "mine":
      content = .mine(
        text: string(j["text"]), author: j["author"] as? String,
        state: Item.SendState(rawValue: string(j["state"])) ?? .sent)
    case "answer":
      content = .answer(blocks: blocks(j["blocks"]), done: bool(j["done"]))
    case "work":
      content = .work(
        steps: list(j["steps"]).map {
          WorkStep(
            label: string($0["label"]), detail: $0["detail"] as? String,
            state: WorkStep.State(rawValue: string($0["state"])) ?? .done)
        }, since: time(j["since"]), seconds: number(j["seconds"]))
    case "question":
      content = .question(list(j["questions"]).map(question), answered: answers(j["answered"]))
    case "card":
      content = .card(
        change: string(j["tone"]) == "change", title: string(j["title"]),
        parts: list(j["parts"]).compactMap(part), actions: list(j["actions"]).map(action),
        state: Item.CardState(rawValue: string(j["state"])), note: j["note"] as? String)
    case "notice":
      content = .notice(text: string(j["text"]), action: (j["action"] as? JSON).map(action))
    case "day":
      content = .day(string(j["text"]))
    default:
      return nil
    }
    return Item(id: id, at: time(j["at"]), content: content)
  }

  static func blocks(_ raw: Any?) -> [Block] { list(raw).compactMap(block) }

  static func block(_ j: JSON) -> Block? {
    switch string(j["type"] ?? j["kind"]) {
    case "heading": return .heading(level: Int(number(j["level"]) ?? 2), spans: spans(j["spans"]))
    case "text": return .text(spans(j["spans"]))
    case "list":
      let ordered = bool(j["ordered"])
      var next: [Int: Int] = [0: Int(number(j["start"]) ?? 1)]
      return .list(
        list(j["items"]).map { raw in
          let depth = min(max(Int(number(raw["depth"]) ?? 0), 0), 5)
          let own = raw["ordered"].map(bool) ?? ordered
          let n = next[depth] ?? 1
          next[depth] = n + 1
          for deeper in (depth + 1)...6 { next[deeper] = nil }
          return ListItem(
            spans: spans(raw["spans"]), depth: depth, number: own ? n : nil,
            checked: raw["checked"] as? Bool)
        })
    case "code":
      return .code(language: (j["lang"] ?? j["language"]) as? String, text: string(j["text"]))
    case "quote":
      if let inner = j["blocks"] { return .quote(blocks(inner)) }
      return .quote([.text(spans(j["spans"]))])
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
      span.href = (j["href"] ?? j["link"]) as? String
      if let chip = j["chip"] as? JSON {
        span.chip = .init(title: string(chip["title"]), progress: number(chip["progress"]) ?? 0)
        if span.href == nil { span.href = (chip["href"] ?? chip["url"]) as? String }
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
    let facts: [[String]] = (j["facts"] as? [Any] ?? []).compactMap { raw in
      if let pair = raw as? [Any], pair.count >= 2 { return [string(pair[0]), string(pair[1])] }
      if let pair = raw as? JSON { return [string(pair["label"]), string(pair["value"] ?? pair["text"])] }
      return nil
    }
    return CardPart(
      kind: kind, text: string(j["text"] ?? j["label"]), facts: facts,
      url: (j["url"] ?? j["href"]) as? String)
  }

  static func action(_ j: JSON) -> CardAction {
    CardAction(id: string(j["id"]), label: string(j["label"]), main: bool(j["main"]))
  }

  /// One list of chosen words per question, in the order of the questions.
  private static func answers(_ raw: Any?) -> [[String]]? {
    if let one = raw as? String { return [[one]] }
    guard let all = raw as? [Any], !(raw is NSNull) else { return nil }
    return all.map { ($0 as? [Any])?.map(string) ?? [string($0)] }
  }

  private static func list(_ raw: Any?) -> [JSON] { (raw as? [Any] ?? []).compactMap { $0 as? JSON } }
  static func string(_ raw: Any?) -> String { raw as? String ?? "" }
  static func bool(_ raw: Any?) -> Bool { raw as? Bool ?? (raw as? NSNumber)?.boolValue ?? false }
  static func number(_ raw: Any?) -> Double? {
    let value = (raw as? NSNumber)?.doubleValue ?? raw as? Double ?? (raw as? Int).map(Double.init)
    return value.flatMap { $0.isFinite ? $0 : nil }
  }
  /// Milliseconds since 1970, or an ISO date.
  static func time(_ raw: Any?) -> Double {
    if let n = number(raw) { return n }
    guard let s = raw as? String else { return 0 }
    let f = ISO8601DateFormatter()
    f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    if let d = f.date(from: s) { return d.timeIntervalSince1970 * 1000 }
    f.formatOptions = [.withInternetDateTime]
    return (f.date(from: s)?.timeIntervalSince1970 ?? 0) * 1000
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
        let mark = item.checked.map { $0 ? "☑ " : "☐ " } ?? item.number.map { "\($0). " } ?? "• "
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
