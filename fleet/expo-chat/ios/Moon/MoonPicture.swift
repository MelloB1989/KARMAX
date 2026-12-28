import Foundation

/// The moon of README.md, "The figure", computed point by point. The same
/// arithmetic is in MoonShader for the living one; this one makes the still
/// pictures in chips.
struct MoonLook: Hashable {
  struct Tint: Hashable {
    var r: Double, g: Double, b: Double

    func mixed(_ other: Tint, _ t: Double) -> Tint {
      Tint(r: r + (other.r - r) * t, g: g + (other.g - g) * t, b: b + (other.b - b) * t)
    }
  }

  /// The colours at one point of the way: they mix between two stages, and
  /// outside of them the nearest one holds.
  struct Stage: Hashable {
    var at: Double
    var shine: Tint, limb: Tint, halo: Tint

    static func at(_ progress: Double, of stages: [Stage]) -> Stage? {
      guard let after = stages.firstIndex(where: { $0.at >= progress }) else { return stages.last }
      guard after > 0 else { return stages[0] }
      let from = stages[after - 1], to = stages[after]
      let t = to.at > from.at ? (progress - from.at) / (to.at - from.at) : 1
      return Stage(
        at: progress, shine: from.shine.mixed(to.shine, t), limb: from.limb.mixed(to.limb, t), halo: from.halo.mixed(to.halo, t))
    }
  }

  var night = Tint(r: 0.082, g: 0.102, b: 0.149)
  var shine = Tint(r: 0.173, g: 0.212, b: 0.314)
  var light = Tint(r: 0.969, g: 0.976, b: 0.996)
  var limb = Tint(r: 0.749, g: 0.792, b: 0.886)
  var relief = Tint(r: 0.337, g: 0.392, b: 0.541)
  var halo = Tint(r: 0.969, g: 0.976, b: 0.996)
  /// With a picture only: how much of `relief` lies over the light.
  var veil = 0.0

  /// Under a picture: the night, with the earth's light on it.
  var ground: Tint { night.mixed(shine, 0.2) }
  /// The light a picture gives back, with the colour of the stage in it.
  var sun: Tint { light.mixed(limb, 0.45).mixed(relief, veil) }
}

/// How much light comes from each point of a full moon: the picture an app gave.
struct MoonMap {
  let side: Int
  /// Row by row from the top.
  let light: [UInt8]

  /// At (x, y) in units of the radius, y downwards, between its points.
  func at(_ x: Double, _ y: Double) -> Double {
    let last = Double(side - 1)
    let u = min(max((x + 1) / 2 * Double(side) - 0.5, 0), last), v = min(max((y + 1) / 2 * Double(side) - 0.5, 0), last)
    let column = min(Int(u), side - 2), row = min(Int(v), side - 2)
    let fx = u - Double(column), fy = v - Double(row)
    func point(_ c: Int, _ r: Int) -> Double { Double(light[r * side + c]) }
    let top = point(column, row) * (1 - fx) + point(column + 1, row) * fx
    let low = point(column, row + 1) * (1 - fx) + point(column + 1, row + 1) * fx
    return (top * (1 - fy) + low * fy) / 255
  }

  /// The same for a point as wide as `pixel`: a picture made smaller does not glitter.
  func at(_ x: Double, _ y: Double, pixel: Double) -> Double {
    let q = pixel / 4
    return (at(x - q, y - q) + at(x + q, y - q) + at(x - q, y + q) + at(x + q, y + q)) / 4
  }
}

enum MoonMath {
  /// Half the width of the soft edge between light and dark, as a phase.
  static let falloff = 0.05
  /// What the night takes of the light of a picture. The rest is the earth's.
  static let dark = 0.86

  static func smooth(_ a: Double, _ b: Double, _ x: Double) -> Double {
    let t = min(max((x - a) / (b - a), 0), 1)
    return t * t * (3 - 2 * t)
  }

  /// How much sunlight reaches (x, y) of a ball: it falls off softly on the day's side.
  static func ball(_ x: Double, _ y: Double, phase: Double) -> Double {
    if phase < 0.004 || phase > 0.996 { return phase.rounded() }
    let z = max(1 - x * x - y * y, 0).squareRoot(), away = 1 - 2 * phase
    let wide = 0.3 * min(1, 0.25 + 2 * phase) + 0.48 * max(0, phase - 0.5)
    return smooth(-0.02, wide, x * max(1 - away * away, 0).squareRoot() - z * away)
  }

  static func phase(_ angle: Double) -> Double { (1 - cos(angle)) / 2 }
  static func angle(_ phase: Double) -> Double { acos(1 - 2 * min(max(phase, 0), 1)) }

  /// Colour (premultiplied) at (x, y), in units of the radius, y downwards.
  /// `soft`: with falloff and depth; below 28 pt two clean shapes.
  /// `round`: a picture is lit as a ball, for a small moon that stands still.
  static func colour(x: Double, y: Double, phase: Double, pixel: Double, soft: Bool, look: MoonLook, map: MoonMap? = nil, round: Bool = false)
    -> (Double, Double, Double, Double)
  {
    let r = (x * x + y * y).squareRoot()
    let cover = min(max((1 - r) / pixel + 0.5, 0), 1)
    if cover <= 0 { return (0, 0, 0, 0) }
    // Which phase just reaches this point: 0 at the right edge, 1 at the left.
    let half = max(1 - y * y, 0.0001).squareRoot()
    let reached = (1 - min(max(x / half, -1), 1)) / 2
    let shift = soft || map != nil ? falloff * min(1, min(phase, 1 - phase) * 20) : 0
    let least = pixel * 0.5 / half / 2
    let lit = phase < 0.004 ? 0 : phase > 0.996 ? 1 : 1 - smooth(phase - max(shift, least), phase + max(shift, least), reached)
    func mix(_ a: Double, _ b: Double, _ t: Double) -> Double { a + (b - a) * min(max(t, 0), 1) }
    if let map {
      let share = map.at(x, y, pixel: pixel) * (1 - dark * (1 - (round ? ball(x, y, phase: phase) : lit)))
      let c = look.ground.mixed(look.sun, share)
      return (c.r * cover, c.g * cover, c.b * cover, cover)
    }
    let deep = min(((x + 0.3) * (x + 0.3) + (y + 0.15) * (y + 0.15)).squareRoot() / 1.35, 1)
    let rim = r < 0.8 ? 0.35 * max(r - 0.35, 0) / 0.45 : 0.35 + 0.65 * (r - 0.8) / 0.2
    func channel(_ c: KeyPath<MoonLook.Tint, Double>) -> Double {
      let night = soft ? mix(look.shine[keyPath: c], look.night[keyPath: c], deep) : look.shine[keyPath: c]
      let day = soft ? mix(look.light[keyPath: c], look.limb[keyPath: c], rim) : look.light[keyPath: c]
      return mix(night, day, lit) * cover
    }
    return (channel(\.r), channel(\.g), channel(\.b), cover)
  }

  /// A square picture, RGBA with premultiplied alpha.
  static func pixels(size: Int, phase: Double, soft: Bool, look: MoonLook, map: MoonMap? = nil, round: Bool = false)
    -> [UInt8]
  {
    var out = [UInt8](repeating: 0, count: size * size * 4)
    let half = Double(size) / 2
    for row in 0..<size {
      for column in 0..<size {
        let c = colour(
          x: (Double(column) + 0.5) / half - 1, y: (Double(row) + 0.5) / half - 1, phase: phase, pixel: 1 / half,
          soft: soft, look: look, map: map, round: round)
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
