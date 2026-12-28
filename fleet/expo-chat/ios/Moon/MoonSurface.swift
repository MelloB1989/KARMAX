import ImageIO
import MetalKit
import UIKit

/// The picture an app gives the moon for its surface: `theme.moon.picture`. Only how
/// opaque it is counts, and only that is kept: a texture for the living moon, and a small
/// copy for the still ones.
///
/// It is read once, away from the main thread, and all moons share it. Until it is there
/// they are not drawn, or stay as they were. When it cannot be read, or takes longer than
/// `patience`, they are the computed ones.
@MainActor
final class MoonSurface {
  /// Sent when a picture is there that was not before, and when one is not waited for any more.
  static let came = Notification.Name("KarmaxChat.MoonSurface.came")

  let texture: MTLTexture?
  let map: MoonMap

  private init(texture: MTLTexture?, map: MoonMap) {
    self.texture = texture
    self.map = map
  }

  /// One app has one moon: only the last picture is kept.
  private static var latest: (uri: String, surface: MoonSurface)?
  private static var reading: String?
  /// It could not be read, or takes long: nobody waits for it.
  private static var late: String?
  private static let patience = 0.5

  static func at(_ uri: String?) -> MoonSurface? {
    guard let uri, let latest, latest.uri == uri else { return nil }
    return latest.surface
  }

  /// It will be there in a moment: until then no moon is drawn.
  static func isComing(_ uri: String?) -> Bool {
    guard let uri else { return false }
    return reading == uri && late != uri
  }

  /// `side`: how large it is drawn at most, in pixels.
  static func read(_ uri: String, side: Int) {
    guard at(uri) == nil, reading != uri else { return }
    reading = uri
    let enough = DispatchWorkItem { if isComing(uri) { giveUp(uri) } }
    DispatchQueue.main.asyncAfter(deadline: .now() + patience, execute: enough)
    let device = MoonShader.device, queue = MoonShader.queue
    DispatchQueue.global(qos: .userInitiated).async {
      let levels = MoonSurface.levels(uri, side: side)
      let texture = levels.flatMap { MoonSurface.texture($0.large, device: device, queue: queue) }
      DispatchQueue.main.async {
        // Another one may have been asked for in the meantime.
        guard reading == uri else { return }
        reading = nil
        guard let levels else { return giveUp(uri) }
        late = nil
        latest = (uri, MoonSurface(texture: texture, map: levels.small))
        NotificationCenter.default.post(name: came, object: nil)
      }
    }
  }

  private static func giveUp(_ uri: String) {
    late = uri
    NotificationCenter.default.post(name: came, object: nil)
  }

  private nonisolated static func levels(_ uri: String, side: Int) -> (large: MoonMap, small: MoonMap)? {
    let url = uri.hasPrefix("/") ? URL(fileURLWithPath: uri) : URL(string: uri)
    let options = [
      kCGImageSourceCreateThumbnailFromImageAlways: true, kCGImageSourceShouldCacheImmediately: true,
      kCGImageSourceThumbnailMaxPixelSize: side,
    ] as [CFString: Any] as CFDictionary
    guard let url, let data = try? Data(contentsOf: url), let source = CGImageSourceCreateWithData(data as CFData, nil),
      let image = CGImageSourceCreateThumbnailAtIndex(source, 0, options), image.width == image.height, image.width > 1
    else { return nil }
    // Without transparency it says nothing about the light.
    switch image.alphaInfo {
    case .none, .noneSkipFirst, .noneSkipLast: return nil
    default: break
    }
    guard let large = light(of: image, side: image.width), let small = light(of: image, side: min(image.width, 96))
    else { return nil }
    return (large, small)
  }

  /// How opaque it is, point by point, the first row on top.
  private nonisolated static func light(of image: CGImage, side: Int) -> MoonMap? {
    var bytes = [UInt8](repeating: 0, count: side * side)
    let drawn = bytes.withUnsafeMutableBytes { room -> Bool in
      guard let context = CGContext(
        data: room.baseAddress, width: side, height: side, bitsPerComponent: 8, bytesPerRow: side,
        space: CGColorSpaceCreateDeviceGray(), bitmapInfo: CGImageAlphaInfo.alphaOnly.rawValue)
      else { return false }
      context.interpolationQuality = .high
      context.draw(image, in: CGRect(x: 0, y: 0, width: side, height: side))
      return true
    }
    return drawn ? MoonMap(side: side, light: bytes) : nil
  }

  private nonisolated static func texture(_ map: MoonMap, device: MTLDevice?, queue: MTLCommandQueue?) -> MTLTexture? {
    let description = MTLTextureDescriptor.texture2DDescriptor(
      pixelFormat: .r8Unorm, width: map.side, height: map.side, mipmapped: true)
    // The smaller levels are for the small moon: it would glitter without them.
    guard let texture = device?.makeTexture(descriptor: description), let buffer = queue?.makeCommandBuffer(),
      let encoder = buffer.makeBlitCommandEncoder()
    else { return nil }
    map.light.withUnsafeBytes { bytes in
      guard let start = bytes.baseAddress else { return }
      texture.replace(
        region: MTLRegionMake2D(0, 0, map.side, map.side), mipmapLevel: 0, withBytes: start, bytesPerRow: map.side)
    }
    encoder.generateMipmaps(for: texture)
    encoder.endEncoding()
    buffer.commit()
    return texture
  }
}
