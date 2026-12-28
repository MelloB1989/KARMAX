import UIKit

extension NSAttributedString.Key {
  /// Height of the line, in points. Set by hand so that a font's own idea of
  /// its height never moves the rhythm of the page.
  static let line = NSAttributedString.Key("chat.line")
  /// Room above the first line of a list item.
  static let lead = NSAttributedString.Key("chat.lead")
  /// A run of code inside a sentence; the value is the colour behind it.
  static let inlineCode = NSAttributedString.Key("chat.code")
  static let target = NSAttributedString.Key("chat.target")
}

/// A text that is laid out once, can grow at its end without touching the lines
/// above, and draws itself. Measuring and drawing use the very same lines, so a
/// row is never a pixel off from what was measured.
@MainActor
final class TextLayout: NSObject, NSLayoutManagerDelegate {
  private struct Fade {
    var range: NSRange
    var birth: CFTimeInterval
  }

  static let fadeTime: CFTimeInterval = 0.24

  /// The colour in which new words arrive; they settle into their own.
  var arrival: UIColor?

  private let storage = NSTextStorage()
  private let manager = NSLayoutManager()
  private let container: NSTextContainer
  private var fades: [Fade] = []
  private(set) var size = CGSize.zero

  var text: NSAttributedString { storage }
  var isFading: Bool { !fades.isEmpty }

  init(_ text: NSAttributedString, width: CGFloat, lines: Int = 0) {
    container = NSTextContainer(size: CGSize(width: width, height: .greatestFiniteMagnitude))
    container.lineFragmentPadding = 0
    container.maximumNumberOfLines = lines
    if lines > 0 { container.lineBreakMode = .byTruncatingTail }
    super.init()
    manager.delegate = self
    manager.usesFontLeading = false
    manager.addTextContainer(container)
    storage.addLayoutManager(manager)
    storage.setAttributedString(text)
    measure()
  }

  func setWidth(_ width: CGFloat) {
    guard abs(container.size.width - width) > 0.01 else { return }
    container.size.width = width
    measure()
  }

  private func measure() {
    manager.ensureLayout(for: container)
    let used = manager.usedRect(for: container)
    size = CGSize(width: ceil(used.maxX), height: ceil(used.maxY))
  }

  /// Where each line ends, from the top.
  var lineEnds: [CGFloat] {
    var ends: [CGFloat] = []
    var glyph = 0
    let count = manager.numberOfGlyphs
    while glyph < count {
      var line = NSRange()
      ends.append(manager.lineFragmentRect(forGlyphAt: glyph, effectiveRange: &line).maxY)
      glyph = max(NSMaxRange(line), glyph + 1)
    }
    // The empty line after a line end at the very end.
    if manager.extraLineFragmentTextContainer != nil { ends.append(manager.extraLineFragmentRect.maxY) }
    return ends
  }

  /// The words above this height.
  func beginning(until bottom: CGFloat) -> String {
    let glyphs = manager.glyphRange(forBoundingRect: CGRect(x: 0, y: 0, width: container.size.width, height: max(bottom - 2, 1)), in: container)
    let range = manager.characterRange(forGlyphRange: glyphs, actualGlyphRange: nil)
    return (storage.string as NSString).substring(with: range)
  }

  /// Makes the text equal to `new`, changing only what comes after the part
  /// both have in common. What is new fades in when `birth` is given, word by
  /// word, each a little after the one before it. Returns what has to be drawn.
  func grow(to new: NSAttributedString, birth: CFTimeInterval?) -> CGRect? {
    let keep = commonLength(storage, new)
    if keep == storage.length, keep == new.length { return nil }
    let old = storage.length
    let removed = NSRange(location: keep, length: old - keep)
    let added = NSRange(location: keep, length: new.length - keep)
    // Where the change stood before it. A word that goes to the next line, or a link that
    // becomes a chip there, leaves a line above what is new, and that has to be drawn too.
    var before = CGFloat.greatestFiniteMagnitude
    if old > 0 {
      let glyph = manager.glyphIndexForCharacter(at: min(max(keep - 1, 0), old - 1))
      before = manager.lineFragmentRect(forGlyphAt: glyph, effectiveRange: nil).minY
    }
    storage.beginEditing()
    storage.replaceCharacters(in: removed, with: new.attributedSubstring(from: added))
    storage.endEditing()
    measure()
    fades.removeAll { NSMaxRange($0.range) > keep }
    if let birth {
      // Only text that was not there fades; a word that merely became bold does not.
      let fresh = NSRange(location: max(keep, old), length: max(new.length - max(keep, old), 0))
      var delay: CFTimeInterval = 0
      (storage.string as NSString).enumerateSubstrings(
        in: fresh, options: [.byWords, .substringNotRequired]
      ) { [self] _, _, enclosing, _ in
        fades.append(Fade(range: enclosing, birth: birth + delay))
        delay += 0.012
      }
      if delay == 0, fresh.length > 0 { fades.append(Fade(range: fresh, birth: birth)) }
    }
    let glyphs = manager.glyphRange(
      forCharacterRange: NSRange(location: keep, length: max(new.length - keep, 0)), actualCharacterRange: nil)
    var dirty = manager.boundingRect(forGlyphRange: glyphs, in: container)
    dirty.origin.x = 0
    dirty.size.width = container.size.width
    let bottom = max(size.height, dirty.maxY)
    dirty.origin.y = min(dirty.minY, before) - 4
    dirty.size.height = bottom - dirty.minY + 40
    return dirty
  }

  private func commonLength(_ a: NSAttributedString, _ b: NSAttributedString) -> Int {
    let same = (a.string as NSString).commonPrefix(with: b.string, options: .literal) as NSString
    let limit = min(same.length, min(a.length, b.length))
    var at = 0
    while at < limit {
      var ra = NSRange(), rb = NSRange()
      let whole = NSRange(location: 0, length: limit)
      let left = a.attributes(at: at, longestEffectiveRange: &ra, in: whole)
      let right = b.attributes(at: at, longestEffectiveRange: &rb, in: whole)
      if !(left as NSDictionary).isEqual(to: right) { return at }
      at = min(NSMaxRange(ra), NSMaxRange(rb))
    }
    return limit
  }

  func settle() { fades.removeAll() }

  /// The area that changes in the next frame because words are still fading.
  func fadingArea(at now: CFTimeInterval) -> CGRect? {
    guard let first = fades.first, let last = fades.last else { return nil }
    let range = NSUnionRange(first.range, last.range)
    fades.removeAll { now - $0.birth >= TextLayout.fadeTime }
    let glyphs = manager.glyphRange(forCharacterRange: clamp(range), actualCharacterRange: nil)
    return manager.boundingRect(forGlyphRange: glyphs, in: container).insetBy(dx: -8, dy: -8)
  }

  private func clamp(_ range: NSRange) -> NSRange {
    NSIntersectionRange(range, NSRange(location: 0, length: storage.length))
  }

  // MARK: Drawing

  func draw(in area: CGRect, now: CFTimeInterval) {
    guard storage.length > 0, let context = UIGraphicsGetCurrentContext() else { return }
    let wanted = manager.glyphRange(forBoundingRect: area, in: container)
    drawCodeGround(wanted)
    var from = wanted.location
    let end = NSMaxRange(wanted)
    for fade in fades {
      let glyphs = manager.glyphRange(forCharacterRange: clamp(fade.range), actualCharacterRange: nil)
      if NSMaxRange(glyphs) <= from { continue }
      if glyphs.location >= end { break }
      if glyphs.location > from { drawGlyphs(from, glyphs.location) }
      let t = min(max((now - fade.birth) / TextLayout.fadeTime, 0), 1)
      let shown = 1 - pow(1 - t, 2)
      if shown > 0 {
        let box = manager.boundingRect(forGlyphRange: glyphs, in: container).insetBy(dx: -4, dy: -4)
        context.saveGState()
        context.setAlpha(shown)
        context.beginTransparencyLayer(in: box, auxiliaryInfo: nil)
        context.setAlpha(1)
        drawGlyphs(glyphs.location, NSMaxRange(glyphs))
        if let arrival {
          context.setBlendMode(.sourceAtop)
          arrival.withAlphaComponent(1 - t).setFill()
          context.fill(box)
        }
        context.endTransparencyLayer()
        context.restoreGState()
      }
      from = NSMaxRange(glyphs)
    }
    if from < end { drawGlyphs(from, end) }
  }

  private func drawGlyphs(_ from: Int, _ to: Int) {
    let range = NSRange(location: from, length: to - from)
    manager.drawBackground(forGlyphRange: range, at: .zero)
    manager.drawGlyphs(forGlyphRange: range, at: .zero)
  }

  private func drawCodeGround(_ glyphs: NSRange) {
    let characters = manager.characterRange(forGlyphRange: glyphs, actualGlyphRange: nil)
    storage.enumerateAttribute(.inlineCode, in: characters) { value, range, _ in
      guard let colour = value as? UIColor else { return }
      let font = storage.attribute(.font, at: range.location, effectiveRange: nil) as? UIFont
      let run = manager.glyphRange(forCharacterRange: range, actualCharacterRange: nil)
      let alpha = fades.first { NSIntersectionRange($0.range, range).length > 0 }.map {
        min(max((CACurrentMediaTime() - $0.birth) / TextLayout.fadeTime, 0), 1)
      } ?? 1
      colour.withAlphaComponent(colour.cgColor.alpha * alpha).setFill()
      manager.enumerateEnclosingRects(
        forGlyphRange: run, withinSelectedGlyphRange: NSRange(location: NSNotFound, length: 0), in: container
      ) { rect, _ in
        let height = min(ceil((font?.lineHeight ?? 16) + 3), rect.height)
        let box = CGRect(x: rect.minX - 1, y: rect.maxY - (rect.height + height) / 2, width: rect.width + 2, height: height)
        UIBezierPath(roundedRect: box, cornerRadius: 5).fill()
      }
    }
  }

  // MARK: Where things are

  func target(at point: CGPoint) -> (url: String, range: NSRange)? {
    guard storage.length > 0 else { return nil }
    // A finger is wider than a word: look a little around the point as well.
    for dy in [0, -9, 9] as [CGFloat] {
      let p = CGPoint(x: point.x, y: point.y + dy)
      let glyph = manager.glyphIndex(for: p, in: container)
      let box = manager.boundingRect(forGlyphRange: NSRange(location: glyph, length: 1), in: container)
      guard box.insetBy(dx: -8, dy: -6).contains(p) else { continue }
      var range = NSRange()
      let at = manager.characterIndexForGlyph(at: glyph)
      if let url = storage.attribute(.target, at: at, longestEffectiveRange: &range, in: NSRange(location: 0, length: storage.length)) as? String {
        return (url, range)
      }
    }
    return nil
  }

  /// The gap between two letters that is nearest to the point.
  func index(at point: CGPoint) -> Int {
    guard storage.length > 0 else { return 0 }
    if point.y < 0 { return 0 }
    if point.y > size.height { return storage.length }
    var part: CGFloat = 0
    let at = manager.characterIndex(for: point, in: container, fractionOfDistanceBetweenInsertionPoints: &part)
    let whole = (storage.string as NSString).rangeOfComposedCharacterSequence(at: min(at, storage.length - 1))
    return part > 0.5 ? NSMaxRange(whole) : whole.location
  }

  func word(at index: Int) -> NSRange {
    let all = storage.string as NSString
    guard all.length > 0 else { return NSRange(location: 0, length: 0) }
    var found: NSRange?
    all.enumerateSubstrings(in: all.lineRange(for: NSRange(location: min(index, all.length - 1), length: 0)), options: [.byWords, .substringNotRequired]) {
      _, range, _, stop in
      if range.location <= index, NSMaxRange(range) >= index { found = range; stop.pointee = true }
    }
    return found ?? all.rangeOfComposedCharacterSequence(at: min(index, all.length - 1))
  }

  /// The words there, with those that stand on a chip.
  func words(in range: NSRange) -> String {
    let part = NSMutableAttributedString(attributedString: storage.attributedSubstring(from: clamp(range)))
    part.enumerateAttribute(.attachment, in: NSRange(location: 0, length: part.length), options: .reverse) { value, range, _ in
      if let value { part.replaceCharacters(in: range, with: (value as? ChipAttachment)?.accessibilityLabel ?? "") }
    }
    return part.string
  }

  func rects(of range: NSRange) -> [CGRect] {
    var out: [CGRect] = []
    let glyphs = manager.glyphRange(forCharacterRange: clamp(range), actualCharacterRange: nil)
    manager.enumerateEnclosingRects(
      forGlyphRange: glyphs, withinSelectedGlyphRange: NSRange(location: NSNotFound, length: 0), in: container
    ) { rect, _ in out.append(rect) }
    return out
  }

  var targets: [(url: String, range: NSRange)] {
    var out: [(String, NSRange)] = []
    storage.enumerateAttribute(.target, in: NSRange(location: 0, length: storage.length)) { value, range, _ in
      if let url = value as? String { out.append((url, range)) }
    }
    return out
  }

  // MARK: Lines of a fixed height

  nonisolated func layoutManager(
    _ manager: NSLayoutManager, shouldSetLineFragmentRect rect: UnsafeMutablePointer<CGRect>,
    lineFragmentUsedRect used: UnsafeMutablePointer<CGRect>, baselineOffset: UnsafeMutablePointer<CGFloat>,
    in container: NSTextContainer, forGlyphRange glyphs: NSRange
  ) -> Bool {
    guard let storage = manager.textStorage, storage.length > 0 else { return false }
    let at = min(manager.characterIndexForGlyph(at: glyphs.location), storage.length - 1)
    guard let height = storage.attribute(.line, at: at, effectiveRange: nil) as? CGFloat,
      let font = storage.attribute(.font, at: at, effectiveRange: nil) as? UIFont
    else { return false }
    let lead = storage.attribute(.lead, at: at, effectiveRange: nil) as? CGFloat ?? 0
    rect.pointee.size.height = height + lead
    used.pointee.size.height = height + lead
    // The letters sit in the middle of the line, whatever stands in it.
    baselineOffset.pointee = lead + (height - (font.ascender - font.descender)) / 2 + font.ascender
    return true
  }
}
