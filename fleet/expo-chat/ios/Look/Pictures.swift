import ImageIO
import UIKit

/// Thumbnails of pictures that are on the device. A picture is read at the size it is shown
/// in, never whole: a photo of 48 megapixels costs no more here than a small one.
@MainActor
enum Pictures {
  private static let cache: NSCache<NSString, UIImage> = {
    let cache = NSCache<NSString, UIImage>()
    cache.totalCostLimit = 48 << 20
    return cache
  }()
  private static let queue = DispatchQueue(label: "karmax.chat.pictures", qos: .userInitiated)

  private static func key(_ uri: String, _ side: Int) -> NSString { "\(side) \(uri)" as NSString }

  /// `side`: its longer side in pixels. One that was shown before is there at once.
  static func known(_ uri: String, side: Int) -> UIImage? { cache.object(forKey: key(uri, side)) }

  static func load(_ uri: String, side: Int, _ done: @escaping @MainActor (UIImage?) -> Void) {
    queue.async {
      let image = read(uri, side: side)
      DispatchQueue.main.async {
        MainActor.assumeIsolated {
          if let image { cache.setObject(image, forKey: key(uri, side), cost: Int(image.size.width * image.size.height * 4)) }
          done(image)
        }
      }
    }
  }

  nonisolated private static func read(_ uri: String, side: Int) -> UIImage? {
    guard let url = URL(string: uri) else { return nil }
    let options = [kCGImageSourceShouldCache: false] as CFDictionary
    // What is in the address itself is no file.
    let source = url.isFileURL
      ? CGImageSourceCreateWithURL(url as CFURL, options)
      : url.scheme == "data" ? (try? Data(contentsOf: url)).flatMap { CGImageSourceCreateWithData($0 as CFData, options) } : nil
    guard let source else { return nil }
    let wanted = [
      kCGImageSourceCreateThumbnailFromImageAlways: true,
      kCGImageSourceCreateThumbnailWithTransform: true,
      kCGImageSourceShouldCacheImmediately: true,
      kCGImageSourceThumbnailMaxPixelSize: side,
    ] as CFDictionary
    return CGImageSourceCreateThumbnailAtIndex(source, 0, wanted).map { UIImage(cgImage: $0) }
  }
}
