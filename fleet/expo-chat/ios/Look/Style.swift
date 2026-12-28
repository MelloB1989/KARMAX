import UIKit

/// The theme as it applies right now: one appearance, one text size.
/// A new one is made when either changes; nothing in it ever changes.
@MainActor
final class Style {
  struct Palette {
    var background, surface, raised, glass, text, muted, line, accent, onAccent: UIColor
    var mine: [UIColor]
    /// What has just come.
    var live: UIColor
    var onMine, waiting, broken, done, added, onAdded: UIColor
  }

  enum Role { case body, bodyStrong, medium, tight, tightMedium, small, smallStrong, code, title1, title2, title3, display }

  let palette: Palette
  private let ground: MoonLook
  private let stages: [MoonLook.Stage]
  /// Where the picture of the moon's surface is, if the app gave one.
  let moonPicture: String?
  /// Three colours for the one glow, or none.
  let aurora: [MoonLook.Tint]
  let isDark: Bool
  let radius: (bubble: CGFloat, card: CGFloat, field: CGFloat, code: CGFloat)
  /// Wider on a wide screen, so that lines stay readable.
  private(set) var gutter: CGFloat
  private let leastGutter: CGFloat
  /// Room beside the text on a wide screen, which a wide table may use. None on a phone held upright.
  var spare: CGFloat { gutter - leastGutter }
  let itemGap: CGFloat
  let blockGap: CGFloat
  /// How much larger than normal text is, from 0.8 to 2.
  let scale: CGFloat
  let reduceMotion = UIAccessibility.isReduceMotionEnabled
  let reduceTransparency = UIAccessibility.isReduceTransparencyEnabled
  private let sizes: (display: CGFloat, title: CGFloat, heading: CGFloat, body: CGFloat, fact: CGFloat, mono: CGFloat)
  private let leading: (tight: CGFloat, body: CGFloat)
  private let faces: [String: String]
  private var fonts: [String: UIFont] = [:]

  init(theme: JSON, traits: UITraitCollection) {
    isDark = traits.userInterfaceStyle == .dark
    let dark = isDark
    let given = theme[dark ? "dark" : "light"] as? JSON ?? [:]
    func colour(_ name: String, _ forLight: UInt32, _ forDark: UInt32) -> UIColor {
      UIColor(css: given[name] as? String) ?? UIColor(hex: dark ? forDark : forLight)
    }
    let background = colour("background", 0xF6F8FB, 0x0B0F1A)
    let raised = colour("raised", 0xFFFFFF, 0x1C2334)
    palette = Palette(
      background: background, surface: colour("surface", 0xEBEFF5, 0x131929), raised: raised,
      glass: UIColor(css: given["glass"] as? String) ?? raised.withAlphaComponent(0.6),
      text: colour("text", 0x121826, 0xE9EDF6), muted: colour("muted", 0x576178, 0x97A1B8),
      line: colour("line", 0xD8DEE8, 0x2A3348), accent: colour("accent", 0x24408F, 0xC9D8FF),
      onAccent: colour("onAccent", 0xFFFFFF, 0x0B0F1A), mine: Style.gradient(given["mine"]) ?? [colour("mine", 0x1F305B, 0x26304A)],
      live: UIColor(css: given["live"] as? String) ?? colour("accent", 0x24408F, 0xC9D8FF),
      onMine: colour("onMine", 0x121826, 0xE9EDF6), waiting: colour("waiting", 0x8F5A00, 0xF0B95B),
      broken: colour("broken", 0xB3261E, 0xFF8078), done: colour("done", 0x1C6B44, 0x7ED6A5),
      added: colour("added", 0xE0EAFF, 0x1D2B4D), onAdded: colour("onAdded", 0x14275C, 0xDCE6FF))
    let sky = given["moon"] as? JSON ?? [:]
    let plain = MoonLook()
    func tint(_ name: String, _ standard: MoonLook.Tint) -> MoonLook.Tint {
      UIColor(css: sky[name] as? String)?.tint ?? standard
    }
    ground = MoonLook(
      night: tint("night", plain.night), light: tint("light", plain.light), relief: tint("relief", plain.relief),
      veil: min(max(Reader.number(sky["veil"]) ?? 0, 0), 1))
    moonPicture = (theme["moon"] as? JSON)?["picture"] as? String
    stages = (sky["stages"] as? [Any] ?? []).compactMap { raw in
      guard let stage = raw as? JSON, let at = Reader.number(stage["at"]) else { return nil }
      func own(_ name: String, _ standard: MoonLook.Tint) -> MoonLook.Tint {
        UIColor(css: stage[name] as? String)?.tint ?? standard
      }
      return .init(at: at, shine: own("shine", plain.shine), limb: own("limb", plain.limb), halo: own("halo", plain.halo))
    }
    aurora = (given["aurora"] as? [Any] ?? []).compactMap { UIColor(css: $0 as? String)?.tint }

    func group(_ name: String) -> (String, CGFloat) -> CGFloat {
      let values = theme[name] as? JSON ?? [:]
      return { key, standard in Reader.number(values[key]).map { CGFloat($0) } ?? standard }
    }
    let size = group("size"), lead = group("leading"), round = group("radius"), space = group("space")
    sizes = (size("display", 34), size("title", 24), size("heading", 19), size("body", 16), size("fact", 13), size("mono", 14))
    leading = (lead("tight", 1.18), lead("body", 1.5))
    radius = (round("bubble", 20), round("card", 22), round("field", 24), round("code", 14))
    leastGutter = space("gutter", 20)
    gutter = leastGutter
    itemGap = space("item", 20)
    blockGap = space("block", 12)
    faces = (theme["font"] as? JSON ?? [:]).compactMapValues { $0 as? String }
    let body = UIFontMetrics(forTextStyle: .body).scaledValue(for: 100, compatibleWith: traits)
    scale = min(max(body / 100, 0.8), 2)
  }

  /// The moon in the colours of how far it is.
  func moon(at progress: Double) -> MoonLook {
    var look = ground
    if let stage = MoonLook.Stage.at(progress, of: stages) {
      (look.shine, look.limb, look.halo) = (stage.shine, stage.limb, stage.halo)
    }
    return look
  }

  /// The surface of the moon, once it has been read.
  var surface: MoonSurface? { MoonSurface.at(moonPicture) }
  /// It is being read, and no moon is drawn before.
  var awaitsSurface: Bool { MoonSurface.isComing(moonPicture) }

  /// One colour, or two for a gradient.
  private static func gradient(_ raw: Any?) -> [UIColor]? {
    let names = raw as? [String] ?? (raw as? String).map { [$0] } ?? []
    let colours = names.compactMap { UIColor(css: $0) }
    return colours.isEmpty ? nil : colours
  }

  func fit(_ width: CGFloat) { gutter = max(leastGutter, ((width - 720) / 2).rounded()) }

  /// Titles grow less than text: at 200 % a heading would else be one word wide.
  func factor(_ role: Role) -> CGFloat {
    switch role {
    case .display, .title1: return 1 + (scale - 1) * 0.55
    case .title2, .title3: return 1 + (scale - 1) * 0.8
    default: return scale
    }
  }

  private func size(_ role: Role) -> CGFloat {
    switch role {
    case .body, .bodyStrong, .medium, .tight, .tightMedium, .title3: return sizes.body
    case .small, .smallStrong: return sizes.fact
    case .code: return sizes.mono
    case .title1: return sizes.title
    case .title2: return sizes.heading
    case .display: return sizes.display
    }
  }

  func line(_ role: Role) -> CGFloat {
    let factor: CGFloat
    switch role {
    case .display: factor = leading.tight
    case .title1, .title2, .title3: factor = 1.3
    case .small, .smallStrong, .tight, .tightMedium: factor = 1.4
    case .code: factor = 1.55
    default: factor = leading.body
    }
    return (size(role) * factor * self.factor(role)).rounded()
  }

  /// A length that belongs to text and grows with it, though not as fast.
  func space(_ points: CGFloat) -> CGFloat { (points * (1 + (scale - 1) * 0.4)).rounded() }

  func font(_ role: Role, bold: Bool = false, italic: Bool = false) -> UIFont {
    let key = "\(role)\(bold)\(italic)"
    if let font = fonts[key] { return font }
    let points = size(role) * factor(role)
    let weight: UIFont.Weight
    let face: String?
    switch role {
    case .body, .tight, .small:
      weight = bold ? .semibold : .regular
      face = bold ? faces["semibold"] : italic ? faces["italic"] : faces["regular"]
    case .medium, .tightMedium: (weight, face) = (.medium, faces["medium"])
    case .bodyStrong, .smallStrong, .title3: (weight, face) = (.semibold, faces["semibold"])
    case .title1, .title2: (weight, face) = (.semibold, faces["semibold"])
    case .display: (weight, face) = (.medium, faces["display"] ?? faces["medium"])
    case .code: (weight, face) = (bold ? .semibold : .regular, faces["mono"])
    }
    var font: UIFont
    if let face, let own = UIFont(name: face, size: points) {
      font = own
    } else {
      font = role == .code ? .monospacedSystemFont(ofSize: points, weight: weight) : .systemFont(ofSize: points, weight: weight)
    }
    let traits = font.fontDescriptor.symbolicTraits
    if italic, !traits.contains(.traitItalic) {
      if let slanted = font.fontDescriptor.withSymbolicTraits(traits.union(.traitItalic)) {
        font = UIFont(descriptor: slanted, size: points)
      } else {
        let lean = UIFontDescriptor(name: font.fontName, matrix: CGAffineTransform(a: 1, b: 0, c: 0.2, d: 1, tx: 0, ty: 0))
        font = UIFont(descriptor: lean, size: points)
      }
    }
    fonts[key] = font
    return font
  }

  /// Numbers of equal width, for times and counts that change in place.
  func digits(_ role: Role) -> UIFont {
    let base = font(role)
    let descriptor = base.fontDescriptor.addingAttributes([
      .featureSettings: [[
        UIFontDescriptor.FeatureKey.type: kNumberSpacingType,
        UIFontDescriptor.FeatureKey.selector: kMonospacedNumbersSelector,
      ]]
    ])
    return UIFont(descriptor: descriptor, size: base.pointSize)
  }

  // MARK: Attributes

  func attributes(_ role: Role, colour: UIColor? = nil) -> [NSAttributedString.Key: Any] {
    var out: [NSAttributedString.Key: Any] = [
      .font: font(role), .foregroundColor: colour ?? palette.text, .line: line(role),
      .paragraphStyle: Style.paragraph,
    ]
    // Large letters want to stand closer together.
    switch role {
    case .display: out[.kern] = -0.04 * font(role).pointSize
    case .title1: out[.kern] = -0.02 * font(role).pointSize
    case .title2, .title3: out[.kern] = -0.012 * font(role).pointSize
    default: break
    }
    return out
  }

  private static let paragraph: NSParagraphStyle = {
    let style = NSMutableParagraphStyle()
    style.lineBreakMode = .byWordWrapping
    style.lineBreakStrategy = []
    return style
  }()
}

extension UIColor {
  var tint: MoonLook.Tint {
    var r = CGFloat(0), g = r, b = r, a = r
    getRed(&r, green: &g, blue: &b, alpha: &a)
    return .init(r: Double(r), g: Double(g), b: Double(b))
  }

  convenience init(hex: UInt32) {
    self.init(
      red: CGFloat((hex >> 16) & 0xFF) / 255, green: CGFloat((hex >> 8) & 0xFF) / 255,
      blue: CGFloat(hex & 0xFF) / 255, alpha: 1)
  }

  /// "#rgb", "#rrggbb", "#rrggbbaa", "rgb(…)" and "rgba(…)".
  convenience init?(css: String?) {
    guard let css = css?.trimmingCharacters(in: .whitespaces) else { return nil }
    if css.hasPrefix("#") {
      var digits = String(css.dropFirst())
      if digits.count == 3 || digits.count == 4 { digits = digits.map { "\($0)\($0)" }.joined() }
      if digits.count == 6 { digits += "ff" }
      guard digits.count == 8, let value = UInt32(digits, radix: 16) else { return nil }
      self.init(
        red: CGFloat((value >> 24) & 0xFF) / 255, green: CGFloat((value >> 16) & 0xFF) / 255,
        blue: CGFloat((value >> 8) & 0xFF) / 255, alpha: CGFloat(value & 0xFF) / 255)
      return
    }
    guard css.hasPrefix("rgb"), let open = css.firstIndex(of: "("), let close = css.lastIndex(of: ")") else { return nil }
    let numbers = css[css.index(after: open)..<close].split(whereSeparator: { ", /".contains($0) }).compactMap { Double($0) }
    guard numbers.count >= 3 else { return nil }
    self.init(
      red: numbers[0] / 255, green: numbers[1] / 255, blue: numbers[2] / 255,
      alpha: numbers.count > 3 ? numbers[3] : 1)
  }

  func mixed(with other: UIColor, _ amount: CGFloat) -> UIColor {
    var a = (CGFloat(0), CGFloat(0), CGFloat(0), CGFloat(0)), b = a
    getRed(&a.0, green: &a.1, blue: &a.2, alpha: &a.3)
    other.getRed(&b.0, green: &b.1, blue: &b.2, alpha: &b.3)
    return UIColor(
      red: a.0 + (b.0 - a.0) * amount, green: a.1 + (b.1 - a.1) * amount,
      blue: a.2 + (b.2 - a.2) * amount, alpha: a.3 + (b.3 - a.3) * amount)
  }
}
