import Foundation

/// A file of a message, or one at the field: `ChatFile` of src/types.ts.
struct ChatFile: Equatable {
  var id: String
  var name: String
  var size: Double?
  var type: String
  /// Where its picture is on the device.
  var uri: String?

  var isPicture: Bool { type.hasPrefix("image/") }
}

/// One that goes with the next message.
struct FieldFile: Equatable {
  enum State: String { case waiting, uploading, ready, failed }
  var file: ChatFile
  var state: State
  var progress: Double?
  var note: String?
}

struct AttachOption: Equatable {
  var id: String
  var label: String
  var icon: String
}

/// How the files stand in a bubble: the same rule as src/files.ts. Nothing here needs
/// the picture, so the height is right before it is there.
struct FilesBox {
  struct Frame: Equatable { var x: Double; var y: Double; var width: Double; var height: Double }
  static let gap = 6.0
  static let widest = 240.0
  /// Where there is this much room, as on a tablet, the pictures are larger.
  static let much = 500.0
  static let larger = 360.0
  private(set) var width: Double
  private(set) var height = 0.0
  private(set) var frames: [Frame] = []

  /// Of files in the order of `sorted`.
  init(_ files: [ChatFile], room: Double, card: Double) {
    width = min(room < FilesBox.much ? FilesBox.widest : FilesBox.larger, room)
    let pictures = files.filter(\.isPicture).count
    let half = (width - FilesBox.gap) / 2
    var y = 0.0
    for n in 0..<pictures {
      let last = n == pictures - 1
      // One that is left over has the whole row.
      let wide = last && n % 2 == 0
      let tall = wide ? (width * 0.72).rounded() : half
      frames.append(Frame(x: n % 2 == 1 ? half + FilesBox.gap : 0, y: y, width: wide ? width : half, height: tall))
      if last || n % 2 == 1 { y += tall + FilesBox.gap }
    }
    for _ in pictures..<max(files.count, pictures) {
      frames.append(Frame(x: 0, y: y, width: width, height: card))
      y += card + FilesBox.gap
    }
    height = max(y - FilesBox.gap, 0)
  }

  static func sorted(_ files: [ChatFile]) -> [ChatFile] {
    files.filter(\.isPicture) + files.filter { !$0.isPicture }
  }
}

/// What send does with the files at the field.
enum Uploads {
  case ready, waits, failed

  static func of(_ files: [FieldFile]) -> Uploads {
    if files.contains(where: { $0.state == .failed }) { return .failed }
    return files.contains { $0.state != .ready } ? .waits : .ready
  }
}

extension Reader {
  static func file(_ j: JSON) -> ChatFile? {
    guard let id = j["id"] as? String else { return nil }
    return ChatFile(
      id: id, name: string(j["name"]), size: number(j["size"]), type: string(j["type"]), uri: j["uri"] as? String)
  }

  static func files(_ raw: Any?) -> [ChatFile] {
    FilesBox.sorted((raw as? [Any] ?? []).compactMap { ($0 as? JSON).flatMap(file) })
  }

  static func fieldFiles(_ raw: Any?) -> [FieldFile] {
    (raw as? [Any] ?? []).compactMap { one in
      guard let j = one as? JSON, let file = file(j) else { return nil }
      return FieldFile(
        file: file, state: FieldFile.State(rawValue: string(j["state"])) ?? .waiting, progress: number(j["progress"]),
        note: j["note"] as? String)
    }
  }

  static func attach(_ raw: Any?) -> [AttachOption] {
    (raw as? [Any] ?? []).compactMap { one in
      guard let j = one as? JSON, let id = j["id"] as? String else { return nil }
      return AttachOption(id: id, label: string(j["label"]), icon: string(j["icon"]))
    }
  }

  /// "1.4 MB", in thousands as the phone counts.
  static func size(_ bytes: Double?, _ words: JSON) -> String {
    guard let bytes else { return "" }
    func say(_ key: String, _ n: String) -> String { string(words[key]).replacingOccurrences(of: "{n}", with: n) }
    if bytes < 1000 { return say("bytes", "\(Int(bytes))") }
    if bytes < 999_500 { return say("kilobytes", "\(Int((bytes / 1000).rounded()))") }
    let mega = bytes / 1_000_000
    let tenth = (mega * 10).rounded() / 10
    return say("megabytes", mega < 9.95 && tenth != tenth.rounded() ? "\(tenth)" : "\(Int(mega.rounded()))")
  }

  static func named(_ words: JSON, _ key: String, _ file: ChatFile) -> String {
    string(words[key]).replacingOccurrences(of: "{name}", with: file.name)
  }
}
