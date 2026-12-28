import UIKit

/// A picture or a file, in a bubble or at the field. It has its size before its picture.
@MainActor
final class FileTile: PressControl {
  private(set) var file: ChatFile
  private let style: Style
  private let ink: UIColor
  private let picture = UIImageView()
  private let sign = UIImageView()
  private let name = UILabel()
  private let size = UILabel()
  private var shown: String?
  /// Room at the right that belongs to something else.
  var spare: CGFloat = 0
  /// The sign at the left makes room for another one.
  var hidesSign = false { didSet { if !file.isPicture { sign.alpha = hidesSign ? 0 : 1 } } }

  init(_ file: ChatFile, style: Style, words: JSON, ink: UIColor, ground: UIColor, radius: CGFloat) {
    self.file = file
    self.style = style
    self.ink = ink
    super.init(frame: .zero)
    backgroundColor = ground
    layer.cornerRadius = radius
    layer.cornerCurve = .continuous
    clipsToBounds = true
    picture.contentMode = .scaleAspectFill
    picture.clipsToBounds = true
    picture.alpha = 0
    addSubview(picture)
    sign.contentMode = .center
    sign.tintColor = ink
    sign.image = UIImage(
      systemName: "doc", withConfiguration: UIImage.SymbolConfiguration(pointSize: min(style.font(.body).pointSize, 28) * 1.15, weight: .regular))
    addSubview(sign)
    name.text = file.name
    name.font = style.font(.medium).withSize(style.font(.small).pointSize)
    name.textColor = ink
    // The end of a name says what kind of file it is.
    name.lineBreakMode = .byTruncatingMiddle
    addSubview(name)
    size.text = Reader.size(file.size, words)
    size.font = style.digits(.small)
    size.textColor = ink.withAlphaComponent(0.8)
    addSubview(size)
    sign.alpha = file.isPicture ? 0 : 1
    name.alpha = file.isPicture ? 0 : 1
    size.alpha = file.isPicture ? 0 : 1
    isAccessibilityElement = true
    accessibilityTraits = file.isPicture ? [.button, .image] : .button
    accessibilityLabel = Reader.named(words, "openFile", file)
    accessibilityValue = size.text
  }

  required init?(coder: NSCoder) { nil }

  /// The same file under the name the server has for it.
  func become(_ new: ChatFile) { file = new }

  static func height(_ style: Style) -> CGFloat { max(56, style.line(.small) * 2 + 16) }

  /// nil: it is still on its way. Empty: it could not be had, and then its name stands there.
  func show(_ uri: String?) {
    guard file.isPicture, let uri, uri != shown, bounds.width > 0 else { return }
    shown = uri
    let side = Int((max(bounds.width, bounds.height) * 1.5 * (window?.screen.scale ?? 3)).rounded())
    if let image = Pictures.known(uri, side: side) {
      picture.image = image
      picture.alpha = 1
      return
    }
    guard !uri.isEmpty else { return lost() }
    Pictures.load(uri, side: side) { [weak self] image in
      guard let self, self.shown == uri else { return }
      guard let image else { return self.lost() }
      self.sign.alpha = 0
      self.name.alpha = 0
      self.picture.image = image
      UIView.animate(withDuration: 0.22, delay: 0, options: [.allowUserInteraction]) { self.picture.alpha = 1 }
    }
  }

  private func lost() {
    guard picture.image == nil else { return }
    sign.alpha = 1
    name.alpha = 1
    setNeedsLayout()
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    picture.frame = bounds
    if file.isPicture {
      name.textAlignment = .center
      let line = style.line(.small)
      sign.frame = CGRect(x: 0, y: bounds.midY - 32, width: bounds.width, height: 36)
      name.frame = CGRect(x: 8, y: bounds.midY + 6, width: max(bounds.width - 16, 0), height: line)
      return
    }
    let line = style.line(.small)
    let side: CGFloat = 40
    sign.frame = CGRect(x: 4, y: 0, width: side, height: bounds.height)
    let left = side + 8
    let room = max(bounds.width - left - 12 - spare, 0)
    let top = ((bounds.height - line * 2) / 2).rounded()
    name.frame = CGRect(x: left, y: top, width: room, height: line)
    size.frame = CGRect(x: left, y: top + line, width: room, height: line)
  }
}

/// The files of a message, on its bubble.
@MainActor
final class FilesView: UIView {
  private(set) var tiles: [FileTile] = []
  static let inset: CGFloat = 6

  init(_ files: [ChatFile], box: FilesBox, style: Style, words: JSON) {
    super.init(frame: CGRect(x: FilesView.inset, y: FilesView.inset, width: box.width, height: box.height))
    let ink = style.palette.onMine
    for (file, frame) in zip(files, box.frames) {
      let tile = FileTile(
        file, style: style, words: words, ink: ink, ground: ink.withAlphaComponent(0.12), radius: max(style.radius.bubble - FilesView.inset, 4))
      tile.frame = CGRect(x: frame.x, y: frame.y, width: frame.width, height: frame.height)
      addSubview(tile)
      tiles.append(tile)
    }
  }

  required init?(coder: NSCoder) { nil }

  func become(_ files: [ChatFile]) {
    for (tile, file) in zip(tiles, files) { tile.become(file) }
  }

  /// What is on the device is shown; the names of the pictures that are not come back.
  func fill(_ pictures: [String: String]) -> [String] {
    var missing: [String] = []
    for tile in tiles where tile.file.isPicture {
      let uri = tile.file.uri ?? pictures[tile.file.id]
      if uri == nil { missing.append(tile.file.id) }
      tile.show(uri)
    }
    return missing
  }
}
