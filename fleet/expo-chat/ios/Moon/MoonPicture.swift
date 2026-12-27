import Foundation

/// The moon, computed point by point. The same arithmetic is in MoonShader for
/// the living one; this one makes still pictures, for chips and rows.
///
/// The ball is lit by a far light that goes round it: `phase` 0 is a new moon,
/// 0.5 a half and 1 a full one. The dark side keeps a trace of earthshine, so
/// that a new moon is still a thing and not a hole.
struct MoonLook: Hashable {
  struct Tint: Hashable { var r: Double, g: Double, b: Double }
  /// The dark side, and the earthshine on it.
  var night = Tint(r: 0.12, g: 0.15, b: 0.22)
  var shine = Tint(r: 0.20, g: 0.24, b: 0.33)
  /// The lit side: the high ground, the ground near the edge, the seas.
  var light = Tint(r: 0.93, g: 0.95, b: 1.0)
  var limb = Tint(r: 0.72, g: 0.78, b: 0.92)
  var relief = Tint(r: 0.60, g: 0.66, b: 0.80)
  /// 0 for a small sign that must read at 12 points, 1 for the big one.
  var detail = 1.0
}

enum MoonMath {
  static func smooth(_ a: Double, _ b: Double, _ x: Double) -> Double {
    let t = min(max((x - a) / (b - a), 0), 1)
    return t * t * (3 - 2 * t)
  }

  static func hash(_ x: Double, _ y: Double, _ z: Double) -> Double {
    func fract(_ v: Double) -> Double { v - v.rounded(.down) }
    var a = fract(x * 0.1031 + 0.137), b = fract(y * 0.1030 + 0.137), c = fract(z * 0.0973 + 0.137)
    let d = a * (b + 33.33) + b * (c + 33.33) + c * (a + 33.33)
    a += d
    b += d
    c += d
    return fract((a + b) * c)
  }

  static func noise(_ x: Double, _ y: Double, _ z: Double) -> Double {
    let ix = x.rounded(.down), iy = y.rounded(.down), iz = z.rounded(.down)
    let fx = x - ix, fy = y - iy, fz = z - iz
    let ux = fx * fx * (3 - 2 * fx), uy = fy * fy * (3 - 2 * fy), uz = fz * fz * (3 - 2 * fz)
    func mix(_ a: Double, _ b: Double, _ t: Double) -> Double { a + (b - a) * t }
    let a = mix(hash(ix, iy, iz), hash(ix + 1, iy, iz), ux)
    let b = mix(hash(ix, iy + 1, iz), hash(ix + 1, iy + 1, iz), ux)
    let c = mix(hash(ix, iy, iz + 1), hash(ix + 1, iy, iz + 1), ux)
    let d = mix(hash(ix, iy + 1, iz + 1), hash(ix + 1, iy + 1, iz + 1), ux)
    return mix(mix(a, b, uy), mix(c, d, uy), uz)
  }

  /// How much of a point is sea (0...1), with a little grain.
  static func ground(_ x: Double, _ y: Double, _ z: Double) -> Double {
    // Pushed about by a second noise, so that the shores are ragged.
    let wx = x + 0.55 * (noise(x * 2.6 + 9.2, y * 2.6 + 1.3, z * 2.6 + 4.7) - 0.5)
    let wy = y + 0.55 * (noise(x * 2.6 + 2.9, y * 2.6 + 7.1, z * 2.6 + 6.3) - 0.5)
    let seas = noise(wx * 1.7 + 3.1, wy * 1.7 + 1.7, z * 1.7 + 5.2) * 0.60
      + noise(wx * 4.3 + 8.3, wy * 4.3 + 2.8, z * 4.3 + 0.4) * 0.40
    let grain = noise(x * 11, y * 11, z * 11) * 0.6 + noise(x * 23, y * 23, z * 23) * 0.4
    return min(max(0.82 * smooth(0.42, 0.68, seas) + 0.30 * (grain - 0.5), 0), 1)
  }

  /// Colour (premultiplied) at (x, y), in units of the radius, y upwards.
  static func colour(x: Double, y: Double, phase: Double, edge: Double, look: MoonLook)
    -> (Double, Double, Double, Double)
  {
    let r2 = x * x + y * y
    let r = r2.squareRoot()
    let cover = 1 - smooth(1 - edge, 1 + edge * 0.2, r)
    if cover <= 0 { return (0, 0, 0, 0) }
    let z = max(1 - r2, 0).squareRoot()
    // The light goes from behind (new) over the right side to the front (full),
    // tilted a little, as one sees it from the middle latitudes.
    let turn = (1 - min(max(phase, 0), 1)) * Double.pi
    let tilt = 20 * Double.pi / 180
    let lx = sin(turn) * cos(tilt), ly = sin(turn) * sin(tilt), lz = cos(turn)
    let facing = x * lx + y * ly + z * lz
    let soft = 0.10 + 0.10 * look.detail
    let lit = smooth(-soft * 0.35, soft * 1.9, facing) * (0.80 + 0.20 * max(facing, 0))
    let sea = MoonMath.ground(x, y, z) * look.detail
    let edgeward = pow(1 - z, 1.6)
    func mix(_ a: Double, _ b: Double, _ t: Double) -> Double { a + (b - a) * t }
    func channel(_ c: KeyPath<MoonLook.Tint, Double>) -> Double {
      let day = mix(mix(look.light[keyPath: c], look.relief[keyPath: c], sea), look.limb[keyPath: c], edgeward * 0.8)
      let night = mix(look.night[keyPath: c], look.shine[keyPath: c], 0.25 + 0.75 * edgeward - 0.2 * sea)
      return mix(night, day, lit) * cover
    }
    return (channel(\.r), channel(\.g), channel(\.b), cover)
  }

  /// A square picture, RGBA with premultiplied alpha.
  static func pixels(size: Int, phase: Double, look: MoonLook) -> [UInt8] {
    var out = [UInt8](repeating: 0, count: size * size * 4)
    let half = Double(size) / 2
    let edge = 1.6 / half
    for row in 0..<size {
      for column in 0..<size {
        let x = (Double(column) + 0.5 - half) / half * 1.02
        let y = -(Double(row) + 0.5 - half) / half * 1.02
        let c = colour(x: x, y: y, phase: phase, edge: edge, look: look)
        let i = (row * size + column) * 4
        out[i] = UInt8(min(max(c.0, 0), 1) * 255 + 0.5)
        out[i + 1] = UInt8(min(max(c.1, 0), 1) * 255 + 0.5)
        out[i + 2] = UInt8(min(max(c.2, 0), 1) * 255 + 0.5)
        out[i + 3] = UInt8(min(max(c.3, 0), 1) * 255 + 0.5)
      }
    }
    return out
  }
}
