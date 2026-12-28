import Foundation

/// What comes after an answer that is still being written waits until its words are out:
/// each new line would push it down, and a tap on a button in it would miss.
struct Waiting {
  /// Words of it are here that are not on the page yet.
  var writes: Bool
  /// It came while somebody looks and has not been on the page.
  var isNew: Bool
  /// A person's message never waits.
  var isMine: Bool

  /// How many rows stand on the page; those after them wait. They are always the last ones:
  /// nothing is pushed in later above a row that one sees already.
  static func standing(_ rows: [Waiting]) -> Int {
    guard let first = rows.firstIndex(where: { $0.writes }) else { return rows.count }
    var count = rows.count
    while count > first + 1, rows[count - 1].isNew, !rows[count - 1].isMine { count -= 1 }
    return count
  }

  /// A new row came in between an answer that is being written and a message of one's own. That
  /// message does not wait, so the row stands as well, and each new line would push it down.
  static func pushes(_ rows: [Waiting]) -> Bool {
    guard let first = rows.firstIndex(where: { $0.writes }), let mine = rows.lastIndex(where: { $0.isMine }) else { return false }
    return first < mine && rows[first..<mine].dropFirst().contains { $0.isNew && !$0.isMine }
  }
}
