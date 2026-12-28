import Foundation

/// Lets a streamed answer appear at a steady walk, whatever the network does.
///
/// Text arrives in lumps: nothing for a second, then forty words. The reveal
/// keeps a cursor, counted in characters over all blocks, and moves it towards
/// what has arrived: slowly when little is waiting, faster the more there is,
/// so that it is never far behind and never bursts. The cursor only ever rests
/// between two words, so a word is never seen half and never moves to the next
/// line after it was drawn.
struct Reveal {
  private(set) var blocks: [Block] = []
  private(set) var done = false
  /// Characters shown of block `index`; all blocks before it are shown whole.
  private(set) var index = 0
  private(set) var shown = 0
  private var budget = 0.0
  private var quiet = 0.0
  /// What was still waiting after the last step, in words, and the even pace of a
  /// burst; 0 = none.
  private var left = 0.0
  private var even = 0.0

  /// Words per second when little is waiting.
  static let floor = 22.0
  /// What is waiting is counted in characters; so many make a word.
  static let perWord = 6.0
  /// The time in which a backlog would be caught up, in seconds.
  static let lag = 0.45
  /// So many words at once are not a gust any more, and the longest time a burst
  /// is written in.
  static let burst = 60.0
  static let longest = 3.5

  init(blocks: [Block] = [], done: Bool = false, whole: Bool = false) {
    self.blocks = blocks
    self.done = done
    if whole { finish() }
  }

  var caughtUp: Bool { index >= blocks.count }
  var finished: Bool { done && caughtUp }
  /// False also when all that has arrived is out and one waits for more.
  var hasMore: Bool {
    guard index < blocks.count else { return false }
    return done || index < blocks.count - 1 || shown < blocks[index].length
  }

  /// Replaces everything from block `from` on. What is shown stays shown.
  mutating func patch(from: Int, blocks tail: [Block], done: Bool) {
    let from = min(max(from, 0), blocks.count)
    let old = index < blocks.count ? blocks[index] : nil
    let wasCaughtUp = caughtUp
    let lastLength = blocks.last?.length ?? 0
    let count = blocks.count
    blocks.replaceSubrange(from..., with: tail)
    self.done = done
    quiet = 0
    if wasCaughtUp, count > 0, blocks.count >= count {
      // The last block was complete as far as one knew; it may have grown.
      if blocks[count - 1].length > lastLength {
        index = count - 1
        shown = lastLength
      }
    }
    if index > blocks.count { index = blocks.count; shown = 0 }
    if index < blocks.count, let old, !old.sameKind(as: blocks[index]) {
      // A paragraph that turned out to be a list: keep about as much of it.
      shown = min(shown, blocks[index].length)
    }
  }

  /// Words that are here and not shown; an estimate is enough, it only sets the pace.
  private var waiting: Double {
    guard index < blocks.count else { return 0 }
    return Double(blocks[index...].reduce(-shown) { $0 + $1.length + 1 }) / Reveal.perWord
  }

  mutating func finish() {
    index = blocks.count
    shown = 0
    left = 0
    even = 0
  }

  /// Moves on by `dt` seconds. Returns the number of words that came out.
  @discardableResult
  mutating func advance(_ dt: Double) -> Int {
    guard index < blocks.count else { return 0 }
    quiet += dt
    let waiting = self.waiting
    // Small pieces are caught up with at once. A burst flows at one even pace until
    // it is out, and what comes meanwhile flows with it: the end arriving does not
    // hurry the beginning.
    if waiting - left >= Reveal.burst {
      even = max(even, waiting / min(Reveal.longest, 0.6 + waiting * 0.005))
    }
    budget += dt * (even > 0 ? max(even, waiting / Reveal.longest) : max(Reveal.floor, waiting / Reveal.lag))
    defer {
      left = self.waiting
      if !hasMore { even = 0 }
    }
    var words = 0
    while index < blocks.count {
      let block = blocks[index]
      let open = index == blocks.count - 1 && !done
      if block.isAtomic {
        // Code and tables are paced by line, further down; a rule is instant.
        index += 1
        shown = 0
        continue
      }
      guard let next = block.wordEnd(after: shown) else {
        if open { budget = min(budget, 1); return words }
        index += 1
        shown = 0
        continue
      }
      // The last word may still grow ("Tues" + "day"): wait for what follows,
      // but not for long, a stream may well pause right after a word.
      if open, next == block.length, quiet < 0.18 { budget = min(budget, 1); return words }
      // A word, a line of code and a row of a table are one step each.
      if budget < 1 { return words }
      budget -= 1
      shown = next
      words += 1
    }
    budget = 0
    return words
  }

  /// What is to be seen now.
  var visible: [Block] {
    guard index < blocks.count else { return blocks }
    var out = Array(blocks[..<index])
    if shown > 0 { out.append(blocks[index].prefix(shown)) }
    return out
  }
}

extension Block {
  /// Length in characters, as the reveal counts them.
  var length: Int {
    switch self {
    case .heading(_, let spans), .text(let spans): return spans.length
    case .list(let items): return items.reduce(0) { $0 + $1.spans.length + 1 }
    case .code(_, let text): return text.count
    case .quote(let blocks): return blocks.reduce(0) { $0 + $1.length + 1 }
    case .table(_, _, let rows): return rows.count + 1
    case .rule: return 1
    }
  }

  var isAtomic: Bool { self == .rule }

  func sameKind(as other: Block) -> Bool {
    switch (self, other) {
    case (.heading, .heading), (.text, .text), (.list, .list), (.code, .code), (.quote, .quote),
      (.table, .table), (.rule, .rule):
      return true
    default: return false
    }
  }

  /// The end of the next piece after `offset`: a word, a line of code, a row.
  func wordEnd(after offset: Int) -> Int? {
    let total = length
    guard offset < total else { return nil }
    switch self {
    case .heading(_, let spans), .text(let spans): return spans.wordEnd(after: offset)
    case .list(let items):
      var start = 0
      for item in items {
        let end = start + item.spans.length + 1
        if offset < end {
          return item.spans.wordEnd(after: offset - start).map { start + $0 } ?? end
        }
        start = end
      }
      return nil
    case .code(_, let text):
      let from = text.index(text.startIndex, offsetBy: offset)
      guard let line = text[from...].firstIndex(of: "\n") else { return total }
      return text.distance(from: text.startIndex, to: line) + 1
    case .quote(let blocks):
      var start = 0
      for block in blocks {
        let end = start + block.length + 1
        if offset < end { return block.wordEnd(after: offset - start).map { start + $0 } ?? end }
        start = end
      }
      return nil
    case .table, .rule: return offset + 1
    }
  }

  func prefix(_ count: Int) -> Block {
    guard count < length else { return self }
    switch self {
    case .heading(let level, let spans): return .heading(level: level, spans: spans.prefix(characters: count))
    case .text(let spans): return .text(spans.prefix(characters: count))
    case .list(let items):
      var left = count
      var out: [ListItem] = []
      for item in items where left > 0 {
        var part = item
        part.spans = item.spans.prefix(characters: left)
        left -= item.spans.length + 1
        out.append(part)
      }
      return .list(out)
    case .code(let language, let text): return .code(language: language, text: String(text.prefix(count)))
    case .quote(let blocks):
      var left = count
      var out: [Block] = []
      for block in blocks where left > 0 {
        out.append(block.prefix(left))
        left -= block.length + 1
      }
      return .quote(out)
    case .table(let align, let head, let rows):
      return .table(align: align, head: head, rows: Array(rows.prefix(max(count - 1, 0))))
    case .rule: return self
    }
  }
}

extension Array where Element == Span {
  /// A chip counts as one character: it comes whole.
  var length: Int { reduce(0) { $0 + $1.length } }

  func prefix(characters count: Int) -> [Span] {
    var left = count
    var out: [Span] = []
    for span in self {
      if left <= 0 { break }
      if span.length <= left {
        out.append(span)
      } else {
        var part = span
        part.text = String(span.text.prefix(left))
        out.append(part)
      }
      left -= span.length
    }
    return out
  }

  func wordEnd(after offset: Int) -> Int? {
    var position = 0
    var inWord = false
    for span in self {
      let end = position + span.length
      if end <= offset { position = end; continue }
      if span.chip != nil {
        if inWord { return position }
        return end
      }
      for character in span.text.dropFirst(Swift.max(offset - position, 0)) {
        let at = Swift.max(position, offset)
        let blank = character.isWhitespace
        if inWord && blank { return at }
        if !blank { inWord = true }
        position = at + 1
        // Scripts without spaces come sign by sign.
        if character.isIdeograph { return position }
      }
      position = end
    }
    return position > offset ? position : nil
  }
}

extension Span {
  var length: Int { chip != nil ? 1 : text.count }
}

extension Character {
  fileprivate var isIdeograph: Bool {
    guard let v = unicodeScalars.first?.value else { return false }
    return (0x3040...0x30FF).contains(v) || (0x3400...0x9FFF).contains(v) || (0x20000...0x2FFFF).contains(v)
  }
}
