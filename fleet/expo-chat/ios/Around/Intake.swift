import UIKit
import UniformTypeIdentifiers

/// Files that come by the clipboard or are dropped on the chat, as files of their own.
@MainActor
enum Intake {
  typealias Taken = (uri: String, name: String, type: String)

  /// What the thing is, if it is a file: a picture first, then whatever else it is told to be.
  static func kind(of item: NSItemProvider) -> UTType? {
    let kinds = item.registeredTypeIdentifiers.compactMap { UTType($0) }
    if let picture = kinds.first(where: { $0.conforms(to: .image) }) { return picture }
    // Words and links are no files, unless they come from one.
    let isFile = kinds.contains { $0.conforms(to: .fileURL) } || (item.suggestedName ?? "").contains(".")
    return kinds.first { kind in
      kind.conforms(to: .data) && !kind.conforms(to: .url) && (isFile || !kind.conforms(to: .text))
    }
  }

  static func take(_ items: [NSItemProvider], then: @escaping @MainActor ([Taken]) -> Void) {
    // Among the caches, as what a picker gives: whoever takes it over may delete it there.
    guard let caches = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first else { return }
    let folder = caches.appendingPathComponent("karmax-chat", isDirectory: true)
    try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
    for item in items {
      guard let kind = kind(of: item) else { continue }
      let given = item.suggestedName
      let word = kind.conforms(to: .image) ? "Picture" : "File"
      _ = item.loadFileRepresentation(forTypeIdentifier: kind.identifier) { url, _ in
        // The file is gone when this returns.
        guard let url else { return }
        let end = kind.preferredFilenameExtension ?? (url.pathExtension.isEmpty ? "bin" : url.pathExtension)
        let own = folder.appendingPathComponent("\(UUID().uuidString.lowercased()).\(end)")
        guard (try? FileManager.default.copyItem(at: url, to: own)) != nil else { return }
        let base = given ?? word
        let name = (base as NSString).pathExtension.isEmpty ? "\(base).\(end)" : base
        let type = kind.preferredMIMEType ?? "application/octet-stream"
        let taken: Taken = (own.absoluteString, name, type)
        DispatchQueue.main.async { then([taken]) }
      }
    }
  }
}
