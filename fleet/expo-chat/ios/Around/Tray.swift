import UIKit

/// The files that go with the next message, small above the text. More than fit are a row
/// one can push.
@MainActor
final class Tray: UIScrollView {
  private var shown: [Holder] = []
  private var style: Style?
  var onOpen: ((String) -> Void)?
  var onRemove: ((String) -> Void)?
  var onRetry: ((String) -> Void)?

  init() {
    super.init(frame: .zero)
    showsHorizontalScrollIndicator = false
    alwaysBounceHorizontal = false
    clipsToBounds = false
    contentInset = UIEdgeInsets(top: 0, left: 14, bottom: 0, right: 14)
    contentInsetAdjustmentBehavior = .never
  }

  required init?(coder: NSCoder) { nil }

  static let side: CGFloat = 72

  func thumbnail(_ file: String) -> UIView? { shown.first { $0.id == file }?.tile }

  /// Of the whole tray; nothing when it is empty.
  var wanted: CGFloat {
    guard let style, !shown.isEmpty else { return 0 }
    let notes = shown.contains { $0.hasNote }
    return 14 + max(Tray.side, FileTile.height(style)) + (notes ? style.line(.small) + 4 : 0)
  }

  func set(_ files: [FieldFile], style: Style, words: JSON, anew: Bool) {
    self.style = style
    let before = anew ? [] : shown
    if anew { shown.forEach { $0.removeFromSuperview() } }
    let added = !anew && window != nil
    shown = files.map { one in
      if let old = before.first(where: { $0.id == one.file.id }) {
        old.take(one)
        return old
      }
      let new = Holder(one, style: style, words: words)
      new.tile.onTap = { [weak self, weak new] in
        guard let self, let new else { return }
        if new.state == .failed { self.onRetry?(new.id) } else { self.onOpen?(new.id) }
      }
      new.away.onTap = { [weak self, weak new] in new.map { self?.onRemove?($0.id) } }
      addSubview(new)
      if added {
        new.alpha = 0
        UIView.animate(withDuration: 0.2, delay: 0, options: [.allowUserInteraction]) { new.alpha = 1 }
      }
      return new
    }
    for old in before where !shown.contains(where: { $0 === old }) {
      UIView.animate(withDuration: 0.16) { old.alpha = 0 } completion: { _ in old.removeFromSuperview() }
    }
    place()
    // The newest is seen.
    if added, files.count > before.count, contentSize.width > bounds.width {
      setContentOffset(CGPoint(x: contentSize.width - bounds.width + contentInset.right, y: 0), animated: !style.reduceMotion)
    }
  }

  private func place() {
    guard let style else { return }
    var x: CGFloat = 0
    let height = max(Tray.side, FileTile.height(style))
    for one in shown {
      let width = one.tile.file.isPicture ? height : min(176 * max(style.space(100) / 100, 1), 260)
      one.frame = CGRect(x: x, y: 14, width: width, height: max(wanted - 14, 0))
      one.side = height
      x += width + 10
    }
    contentSize = CGSize(width: max(x - 10, 0), height: wanted)
    if contentOffset.x == 0 { contentOffset.x = -contentInset.left }
  }

  /// One file with how far it is, and the cross that takes it away.
  @MainActor
  final class Holder: UIView {
    let tile: FileTile
    let away = PressControl()
    private let veil = UIView()
    private let ring: Ring
    private let again = UIImageView()
    private let cross = UIImageView()
    private let disc = UIView()
    private let note = UILabel()
    private let words: JSON
    private var one: FieldFile
    var side: CGFloat = 72 { didSet { setNeedsLayout() } }

    var id: String { one.file.id }
    var state: FieldFile.State { one.state }
    var hasNote: Bool { one.state == .failed && !(one.note ?? "").isEmpty }

    init(_ one: FieldFile, style: Style, words: JSON) {
      self.one = one
      self.words = words
      tile = FileTile(one.file, style: style, words: words, ink: style.palette.text, ground: style.palette.surface, radius: 14)
      tile.spare = 20
      ring = Ring(colour: style.palette.text, still: style.reduceMotion)
      super.init(frame: .zero)
      addSubview(tile)
      veil.isUserInteractionEnabled = false
      veil.backgroundColor = one.file.isPicture ? style.palette.raised.withAlphaComponent(0.62) : .clear
      veil.addSubview(ring)
      again.contentMode = .center
      again.tintColor = style.palette.broken
      again.image = UIImage(systemName: "arrow.clockwise", withConfiguration: UIImage.SymbolConfiguration(pointSize: 18, weight: .semibold))
      veil.addSubview(again)
      tile.addSubview(veil)
      tile.layer.borderColor = style.palette.broken.cgColor
      disc.isUserInteractionEnabled = false
      disc.backgroundColor = style.palette.text
      disc.layer.cornerRadius = 10
      cross.contentMode = .center
      cross.tintColor = style.palette.background
      cross.image = UIImage(systemName: "xmark", withConfiguration: UIImage.SymbolConfiguration(pointSize: 9, weight: .bold))
      disc.addSubview(cross)
      away.addSubview(disc)
      away.isAccessibilityElement = true
      away.accessibilityTraits = .button
      away.accessibilityLabel = Reader.named(words, "removeFile", one.file)
      addSubview(away)
      note.font = style.font(.small)
      note.textColor = style.palette.text
      addSubview(note)
      show()
    }

    required init?(coder: NSCoder) { nil }

    func take(_ new: FieldFile) {
      guard new != one else { return }
      one = new
      tile.become(new.file)
      show()
      setNeedsLayout()
    }

    private func show() {
      let busy = one.state == .waiting || one.state == .uploading
      let failed = one.state == .failed
      veil.alpha = busy || failed ? 1 : 0
      ring.isHidden = !busy
      ring.part = one.state == .uploading ? one.progress.map { CGFloat($0) } : nil
      again.isHidden = !failed
      tile.hidesSign = busy || failed
      tile.layer.borderWidth = failed ? 1.5 : 0
      note.text = hasNote ? one.note : nil
      let size = Reader.size(one.file.size, words)
      let state = failed ? one.note ?? ""
        : one.state == .ready ? Reader.string(words["uploaded"])
        : Reader.string(words["uploading"]).replacingOccurrences(of: "{n}", with: "\(Int(((one.progress ?? 0) * 100).rounded()))")
      tile.accessibilityLabel = Reader.named(words, failed ? "retryFile" : "openFile", one.file)
      tile.accessibilityValue = [state, size].filter { !$0.isEmpty }.joined(separator: ", ")
      tile.accessibilityTraits = busy ? [.button, .updatesFrequently] : .button
    }

    override func layoutSubviews() {
      super.layoutSubviews()
      tile.frame = CGRect(x: 0, y: 0, width: bounds.width, height: side)
      veil.frame = one.file.isPicture ? tile.bounds : CGRect(x: 4, y: 0, width: 40, height: side)
      ring.center = CGPoint(x: veil.bounds.midX, y: veil.bounds.midY)
      again.frame = veil.bounds
      // Large enough for a finger, with its sign in the corner.
      away.frame = CGRect(x: bounds.width - 34, y: -10, width: 44, height: 44)
      disc.frame = CGRect(x: 12, y: 12, width: 20, height: 20)
      cross.frame = disc.bounds
      note.frame = CGRect(x: 0, y: side + 4, width: bounds.width, height: max(bounds.height - side - 4, 0))
      tile.show(one.file.uri)
    }

    override func point(inside point: CGPoint, with event: UIEvent?) -> Bool {
      bounds.contains(point) || away.frame.contains(point)
    }
  }
}

/// How far an upload is; without a part it only turns.
@MainActor
final class Ring: UIView {
  private let track = CAShapeLayer()
  private let line = CAShapeLayer()
  private let still: Bool

  var part: CGFloat? {
    didSet {
      line.strokeEnd = max(0.04, min(part ?? 0.22, 1))
      turn()
    }
  }

  init(colour: UIColor, still: Bool, side: CGFloat = 24) {
    self.still = still
    super.init(frame: CGRect(x: 0, y: 0, width: side, height: side))
    isUserInteractionEnabled = false
    let path = UIBezierPath(
      arcCenter: CGPoint(x: side / 2, y: side / 2), radius: side / 2 - 3, startAngle: -.pi / 2, endAngle: .pi * 1.5, clockwise: true)
    for shape in [track, line] {
      shape.path = path.cgPath
      shape.fillColor = nil
      shape.lineWidth = 2.25
      shape.lineCap = .round
      shape.strokeColor = colour.cgColor
      shape.frame = bounds
      layer.addSublayer(shape)
    }
    track.opacity = 0.3
    line.strokeEnd = 0.22
  }

  required init?(coder: NSCoder) { nil }

  func tint(_ colour: UIColor) { for shape in [track, line] { shape.strokeColor = colour.cgColor } }

  override func didMoveToWindow() {
    super.didMoveToWindow()
    turn()
  }

  private func turn() {
    guard part == nil, window != nil else { return line.removeAnimation(forKey: "turn") }
    guard line.animation(forKey: "turn") == nil else { return }
    let turn = CABasicAnimation(keyPath: "transform.rotation.z")
    turn.fromValue = 0
    turn.toValue = CGFloat.pi * 2
    turn.duration = still ? 4 : 1.1
    turn.repeatCount = .infinity
    turn.isRemovedOnCompletion = false
    line.add(turn, forKey: "turn")
  }
}
