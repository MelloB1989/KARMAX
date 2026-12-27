import Foundation

/// When a person's own message is cut, and how much of it has to be looked at to
/// know. A pasted log is never laid out as a whole to find out that it is long.
struct Fold {
  /// How many lines stay; 0 cuts nothing.
  let lines: Int
  /// Fewer hidden lines than this are not worth a tap.
  static let least = 4

  /// The number of lines from which a message is cut.
  var limit: Int { lines + Fold.least }

  /// The beginning of a text: `limit` lines and one more, as far as line ends say
  /// so, and never more than `units`. A letter is never cut in two. `whole` says
  /// that nothing is left out.
  func head(_ text: String, units: Int) -> (text: String, whole: Bool) {
    var ends = 0, at = text.utf8.startIndex, count = 0
    let bytes = text.utf8
    while at != bytes.endIndex, count < units {
      if bytes[at] == 10 {
        ends += 1
        if ends > limit { break }
      }
      bytes.formIndex(after: &at)
      count += 1
    }
    if at == bytes.endIndex { return (text, true) }
    // Back to where a letter begins: some are many bytes long.
    while at > text.startIndex, String.Index(at, within: text) == nil { bytes.formIndex(before: &at) }
    return (String(text[..<at]), false)
  }

  func cuts(_ count: Int) -> Bool { lines > 0 && count >= limit }
}
