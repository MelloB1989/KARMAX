import UIKit

/// The theme as it applies right now: one appearance, one text size.
/// A new one is made when either changes; nothing in it ever changes.
@MainActor
final class Style {
  struct Palette {
    var background: UIColor
    var surface: UIColor
    var raised: UIColor
    var text: UIColor
    var muted: UIColor
    var accent: UIColor
    var onAccent: UIColor
    var waiting: UIColor
    var broken: UIColor
    var done: UIColor
  }

  enum Role {
    case body, bodyStrong, small, smallStrong, code, title1, title2, title3, display

    /// Size and line height at the normal text size.
    var metrics: (size: CGFloat, line: CGFloat) {
      switch self {
      case .body, .bodyStrong: return (16, 24)
      case .small, .smallStrong: return (13, 18)
      case .code: return (13.5, 20)
      case .title1: return (24, 30)
      case .title2: return (20, 26)
      case .title3: return (17, 24)
      case .display: return (34, 39)
      }
    }
  }

  let palette: Palette
  let isDark: Bool
  let radius: CGFloat
  /// How much larger than normal text is, from 0.8 to 2.
  let scale: CGFloat
  let reduceMotion = UIAccessibility.isReduceMotionEnabled
  let reduceTransparency = UIAccessibility.isReduceTransparencyEnabled
  private let families: (text: String?, display: String?, mono: String?)
  private var fonts: [String: UIFont] = [:]

  init(theme: JSON, traits: UITraitCollection) {
    isDark = traits.userInterfaceStyle == .dark
    let given = theme[isDark ? "dark" : "light"] as? JSON ?? [:]
    func colour(_ name: String, _ standard: UInt32) -> UIColor {
      UIColor(css: given[name] as? String) ?? UIColor(hex: standard)
    }
    if isDark {
      palette = Palette(
        background: colour("background", 0x0B0F1A), surface: colour("surface", 0x141A28),
        raised: colour("raised", 0x1E2638), text: colour("text", 0xE9EDF6), muted: colour("muted", 0x97A1B8),
        accent: colour("accent", 0xC9D8FF), onAccent: colour("onAccent", 0x0B0F1A),
        waiting: colour("waiting", 0xF0B95B), broken: colour("broken", 0xFF8078), done: colour("done", 0x7ED6A5))
    } else {
      palette = Palette(
        background: colour("background", 0xF6F8FB), surface: colour("surface", 0xEBEFF5),
        raised: colour("raised", 0xFFFFFF), text: colour("text", 0x121826), muted: colour("muted", 0x576178),
        accent: colour("accent", 0x24408F), onAccent: colour("onAccent", 0xFFFFFF),
        waiting: colour("waiting", 0x8F5A00), broken: colour("broken", 0xB3261E), done: colour("done", 0x1C6B44))
    }
    radius = Reader.number(theme["radius"]).map { CGFloat($0) } ?? 20
    let names = theme["font"] as? JSON ?? [:]
    families = (names["text"] as? String, names["display"] as? String, names["mono"] as? String)
    let body = UIFontMetrics(forTextStyle: .body).scaledValue(for: 100, compatibleWith: traits)
    scale = min(max(body / 100, 0.8), 2)
  }

  /// Titles grow less than text: at 200 % a heading would else be one word wide.
  func factor(_ role: Role) -> CGFloat {
    switch role {
    case .display, .title1: return 1 + (scale - 1) * 0.55
    case .title2, .title3: return 1 + (scale - 1) * 0.8
    default: return scale
    }
  }

  func line(_ role: Role) -> CGFloat { (role.metrics.line * factor(role)).rounded() }

  /// A length that belongs to text and grows with it, though not as fast.
  func space(_ points: CGFloat) -> CGFloat { (points * (1 + (scale - 1) * 0.4)).rounded() }

  func font(_ role: Role, bold: Bool = false, italic: Bool = false) -> UIFont {
    let key = "\(role)\(bold)\(italic)"
    if let font = fonts[key] { return font }
    let size = role.metrics.size * factor(role)
    let weight: UIFont.Weight
    let family: String?
    switch role {
    case .body, .small: (weight, family) = (bold ? .semibold : .regular, families.text)
    case .bodyStrong, .smallStrong: (weight, family) = (.semibold, families.text)
    case .code: (weight, family) = (bold ? .semibold : .regular, families.mono)
    case .title1, .title2, .title3, .display: (weight, family) = (.semibold, families.display ?? families.text)
    }
    var font = role == .code
      ? UIFont.monospacedSystemFont(ofSize: size, weight: weight) : UIFont.systemFont(ofSize: size, weight: weight)
    if let family, let own = Style.find(family, size: size, weight: weight) { font = own }
    if italic, let slanted = font.fontDescriptor.withSymbolicTraits(font.fontDescriptor.symbolicTraits.union(.traitItalic)) {
      font = UIFont(descriptor: slanted, size: size)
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

  /// A family name with the right weight, or the exact name of one face. In
  /// the second case "Inter-Regular" also leads to "Inter-SemiBold".
  private static func find(_ name: String, size: CGFloat, weight: UIFont.Weight) -> UIFont? {
    let strong = weight.rawValue >= UIFont.Weight.semibold.rawValue
    let stem = name.split(separator: "-").first.map(String.init) ?? name
    if strong {
      for suffix in ["SemiBold", "Semibold", "DemiBold", "Bold", "Medium"] {
        if let font = UIFont(name: "\(stem)-\(suffix)", size: size) { return font }
      }
    }
    if UIFont.familyNames.contains(name) {
      let descriptor = UIFontDescriptor(fontAttributes: [
        .family: name, .traits: [UIFontDescriptor.TraitKey.weight: weight],
      ])
      return UIFont(descriptor: descriptor, size: size)
    }
    return UIFont(name: name, size: size)
  }

  // MARK: Attributes

  func attributes(_ role: Role, colour: UIColor? = nil) -> [NSAttributedString.Key: Any] {
    var out: [NSAttributedString.Key: Any] = [
      .font: font(role), .foregroundColor: colour ?? palette.text, .line: line(role),
      .paragraphStyle: Style.paragraph,
    ]
    // Large letters want to stand closer together.
    switch role {
    case .display: out[.kern] = -0.022 * font(role).pointSize
    case .title1: out[.kern] = -0.016 * font(role).pointSize
    case .title2: out[.kern] = -0.010 * font(role).pointSize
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
