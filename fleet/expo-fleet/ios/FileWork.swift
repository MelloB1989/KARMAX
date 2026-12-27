import CryptoKit
import Foundation
import ImageIO
import UniformTypeIdentifiers

/// What a file needs before it is uploaded, never with all of it in memory.
enum FileWork {
  struct Unreadable: Error {}

  static func sha256(_ url: URL) throws -> String {
    let file = try FileHandle(forReadingFrom: url)
    defer { try? file.close() }
    var sum = SHA256()
    var more = true
    while more {
      try autoreleasepool {
        let part = try file.read(upToCount: 1 << 20) ?? Data()
        more = !part.isEmpty
        sum.update(data: part)
      }
    }
    return sum.finalize().map { String(format: "%02x", $0) }.joined()
  }

  /// A photo as a JPEG whose longer side is `side` at most, upright, and without what the
  /// camera wrote into it, the place among it. False: it stays as it is, for it is small
  /// and no photo, or it moves.
  static func shrink(_ from: URL, to: URL, side: Int, quality: Double) throws -> Bool {
    let options = [kCGImageSourceShouldCache: false] as CFDictionary
    guard let source = CGImageSourceCreateWithURL(from as CFURL, options),
      let kind = CGImageSourceGetType(source).flatMap({ UTType($0 as String) }),
      let facts = CGImageSourceCopyPropertiesAtIndex(source, 0, options) as? [CFString: Any]
    else { throw Unreadable() }
    let width = facts[kCGImagePropertyPixelWidth] as? Int ?? 0
    let height = facts[kCGImagePropertyPixelHeight] as? Int ?? 0
    let photo = kind.conforms(to: .jpeg) || kind.conforms(to: .heic) || kind.conforms(to: .heif)
    if !photo {
      if CGImageSourceGetCount(source) > 1 { return false }
      let known = kind.conforms(to: .png) || kind.conforms(to: .gif) || kind.conforms(to: .webP)
      if known, max(width, height) <= side { return false }
    }
    let wanted = [
      kCGImageSourceCreateThumbnailFromImageAlways: true,
      kCGImageSourceCreateThumbnailWithTransform: true,
      kCGImageSourceThumbnailMaxPixelSize: side,
    ] as CFDictionary
    guard let image = CGImageSourceCreateThumbnailAtIndex(source, 0, wanted),
      let target = CGImageDestinationCreateWithURL(to as CFURL, UTType.jpeg.identifier as CFString, 1, nil)
    else { throw Unreadable() }
    CGImageDestinationAddImage(target, image, [kCGImageDestinationLossyCompressionQuality: quality] as CFDictionary)
    guard CGImageDestinationFinalize(target) else { throw Unreadable() }
    return true
  }
}
