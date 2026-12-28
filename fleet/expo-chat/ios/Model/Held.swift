import Foundation

/// What stands at the top of the window: which part of a row, and how far into it. With another width
/// every line breaks elsewhere, and the same words are to stand there again.
struct Held: Equatable {
  private(set) var part = 0
  /// Of the part, from 0 to 1.
  private(set) var into = 0.0
  /// The row begins this far below the top: then it is its beginning that stays.
  private(set) var below = 0.0

  /// `line` is the top of the window as the row sees it, `tops` where its parts begin.
  init(line: Double, tops: [Double], height: Double) {
    guard line >= 0 else { below = -line; return }
    part = max((tops.firstIndex { $0 > line } ?? tops.count) - 1, 0)
    let (from, to) = Held.ends(part, tops, height)
    into = to > from ? min(max((line - from) / (to - from), 0), 1) : 0
  }

  func line(tops: [Double], height: Double) -> Double {
    guard below == 0 else { return -below }
    let (from, to) = Held.ends(part, tops, height)
    return from + into * max(to - from, 0)
  }

  private static func ends(_ part: Int, _ tops: [Double], _ height: Double) -> (Double, Double) {
    guard part < tops.count else { return (0, height) }
    return (tops[part], part + 1 < tops.count ? tops[part + 1] : height)
  }
}
