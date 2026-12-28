import UIKit

/// Turns spans into text that can be laid out.
@MainActor
enum Typeset {
  static func spans(
    _ spans: [Span], role: Style.Role, colour: UIColor? = nil, style: Style, width: CGFloat
  ) -> NSMutableAttributedString {
    let out = NSMutableAttributedString()
    let base = style.attributes(role, colour: colour)
    for span in spans {
      var attributes = base
      if let chip = span.chip {
        let attachment = ChipAttachment(chip: chip, style: style, maxWidth: width)
        let piece = NSMutableAttributedString(attachment: attachment)
        if let href = span.href { attributes[.target] = href }
        piece.addAttributes(attributes, range: NSRange(location: 0, length: piece.length))
        out.append(piece)
        continue
      }
      if span.bold || span.italic { attributes[.font] = style.font(role, bold: span.bold, italic: span.italic) }
      if span.code {
        let size = style.font(role).pointSize * 0.9
        attributes[.font] = style.font(.code, bold: span.bold).withSize(size)
        attributes[.inlineCode] = style.palette.surface
      }
      if span.strike {
        attributes[.strikethroughStyle] = NSUnderlineStyle.single.rawValue
        attributes[.foregroundColor] = style.palette.muted
      }
      if let href = span.href {
        attributes[.target] = href
        attributes[.underlineStyle] = NSUnderlineStyle.single.rawValue
        attributes[.underlineColor] = style.palette.muted.withAlphaComponent(0.6)
      }
      out.append(NSAttributedString(string: span.text, attributes: attributes))
    }
    return out
  }

  static func plain(_ text: String, _ role: Style.Role, colour: UIColor? = nil, style: Style, centred: Bool = false)
    -> NSAttributedString
  {
    var attributes = style.attributes(role, colour: colour)
    if centred {
      let paragraph = NSMutableParagraphStyle()
      paragraph.alignment = .center
      attributes[.paragraphStyle] = paragraph
    }
    return NSAttributedString(string: text, attributes: attributes)
  }

  static func list(_ items: [ListItem], style: Style, width: CGFloat, colour: UIColor? = nil) -> NSAttributedString {
    let out = NSMutableAttributedString()
    let body = style.font(.body)
    let step = (22 * style.factor(.body)).rounded()
    let digits: [NSAttributedString.Key: Any] = [.font: style.digits(.body)]
    let widest = ceil(items.map { ($0.marker as NSString).size(withAttributes: digits).width }.max() ?? 0)
    for (index, item) in items.enumerated() {
      let hang = max(step, widest + 9)
      let left = CGFloat(item.depth) * step
      let paragraph = NSMutableParagraphStyle()
      paragraph.lineBreakStrategy = []
      paragraph.firstLineHeadIndent = left
      paragraph.headIndent = left + hang
      paragraph.tabStops = [NSTextTab(textAlignment: .natural, location: left + hang)]
      paragraph.defaultTabInterval = hang
      let line = NSMutableAttributedString()
      var mark = style.attributes(.body, colour: style.palette.muted)
      if let checked = item.checked {
        let symbol = NSTextAttachment()
        let configuration = UIImage.SymbolConfiguration(pointSize: body.pointSize * 0.95, weight: .regular)
        symbol.image = UIImage(systemName: checked ? "checkmark.circle.fill" : "circle", withConfiguration: configuration)?
          .withTintColor(checked ? style.palette.accent : style.palette.muted, renderingMode: .alwaysOriginal)
        if let size = symbol.image?.size {
          symbol.bounds = CGRect(x: 0, y: (body.capHeight - size.height) / 2, width: size.width, height: size.height)
        }
        line.append(NSAttributedString(attachment: symbol))
        line.append(NSAttributedString(string: "\t"))
        line.addAttributes(mark, range: NSRange(location: 0, length: line.length))
      } else {
        mark[.font] = style.digits(.body)
        line.append(NSAttributedString(string: item.marker + "\t", attributes: mark))
      }
      line.append(spans(item.spans, role: .body, colour: colour, style: style, width: width - left - hang))
      if index < items.count - 1 {
        line.append(NSAttributedString(string: "\n", attributes: style.attributes(.body)))
      }
      let whole = NSRange(location: 0, length: line.length)
      line.addAttribute(.paragraphStyle, value: paragraph, range: whole)
      if index > 0 {
        // Only the first line of the item may carry the room above it.
        line.addAttribute(.lead, value: style.space(6), range: NSRange(location: 0, length: 1))
      }
      out.append(line)
    }
    return out
  }
}

/// A link to a thing that is on its way somewhere: its moon and its name.
@MainActor
final class ChipAttachment: NSTextAttachment {
  private let key: String
  private let moonPicture: String?
  private var again: (() -> UIImage)?

  init(chip: Span.Chip, style: Style, maxWidth: CGFloat) {
    let font = style.font(.body)
    key = "\(chip.title)|\(chip.progress ?? -1)|\(chip.tone)|\(style.isDark)|\(font.pointSize)|\(Int(maxWidth))"
    moonPicture = style.moonPicture
    super.init(data: nil, ofType: nil)
    let picture = ChipAttachment.draw(chip, style: style, maxWidth: maxWidth)
    image = picture
    bounds = CGRect(
      x: 0, y: ((font.capHeight - picture.size.height) / 2).rounded(), width: picture.size.width, height: picture.size.height)
    accessibilityLabel = chip.title
    if chip.progress != nil, style.moonPicture != nil, style.surface == nil {
      again = { ChipAttachment.draw(chip, style: style, maxWidth: maxWidth) }
      NotificationCenter.default.addObserver(self, selector: #selector(surfaceCame), name: MoonSurface.came, object: nil)
    }
  }

  /// The same chip with the app's moon in it; whoever shows it draws it again.
  @objc private func surfaceCame() {
    guard let again else { return }
    image = again()
    // It may still come after the computed moon was drawn.
    if MoonSurface.at(moonPicture) != nil { self.again = nil }
  }

  required init?(coder: NSCoder) { nil }

  // The streamed text is set anew with each word; an equal chip is the same chip.
  override func isEqual(_ object: Any?) -> Bool { (object as? ChipAttachment)?.key == key }
  override var hash: Int { key.hashValue }

  private static func draw(_ chip: Span.Chip, style: Style, maxWidth: CGFloat) -> UIImage {
    let label = style.font(.medium).withSize(style.font(.medium).pointSize * 0.94)
    let grow = style.factor(.body)
    let height = (26 * grow).rounded()
    let moon = chip.progress == nil ? 0 : (16 * grow).rounded()
    let side = ((moon > 0 ? 6 : 11) * grow).rounded()
    let end = (11 * grow).rounded()
    let gap = moon > 0 ? (7 * grow).rounded() : 0
    let attributes: [NSAttributedString.Key: Any] = [.font: label, .foregroundColor: style.palette.text]
    let natural = ceil((chip.title as NSString).size(withAttributes: attributes).width)
    let textWidth = max(min(natural, maxWidth - side - end - moon - gap - 2), 20)
    let size = CGSize(width: side + moon + gap + textWidth + end, height: height)
    return UIGraphicsImageRenderer(size: size).image { _ in
      style.palette.raised.setFill()
      UIBezierPath(roundedRect: CGRect(origin: .zero, size: size), cornerRadius: height / 2).fill()
      let disc = CGRect(x: side, y: (height - moon) / 2, width: moon, height: moon)
      let comes = style.awaitsSurface
      if let progress = chip.progress, !comes { MoonImage.make(diameter: moon, progress: progress, style: style).draw(in: disc) }
      if chip.tone != .plain, chip.progress != nil, !comes {
        let rim = UIBezierPath(ovalIn: disc.insetBy(dx: 0.75, dy: 0.75))
        rim.lineWidth = 1.5
        (chip.tone == .waiting ? style.palette.waiting : style.palette.broken).setStroke()
        rim.stroke()
      }
      let paragraph = NSMutableParagraphStyle()
      paragraph.lineBreakMode = .byTruncatingTail
      var drawn = attributes
      drawn[.paragraphStyle] = paragraph
      (chip.title as NSString).draw(
        in: CGRect(x: side + moon + gap, y: (height - label.lineHeight) / 2, width: textWidth, height: label.lineHeight),
        withAttributes: drawn)
    }
  }
}
