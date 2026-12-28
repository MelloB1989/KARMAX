import UIKit

/// Leads back to the end. It says so in words only when there is something new.
@MainActor
final class Below: PressControl {
  private let glass = Glass()
  private let label = UILabel()
  private let arrow = UIImageView()
  private var style: Style?
  private(set) var shown = false
  /// It stands at the edge, where words would cover the text: then its colour says what is new.
  var isBeside = false { didSet { if isBeside != oldValue { setNeedsLayout() } } }
  private var speaks: Bool { news && !isBeside }
  var news = false { didSet { if news != oldValue { setNeedsLayout() } } }

  override init(frame: CGRect) {
    super.init(frame: frame)
    glass.isUserInteractionEnabled = false
    addSubview(glass)
    glass.content.addSubview(label)
    glass.content.addSubview(arrow)
    arrow.contentMode = .center
    alpha = 0
    isHidden = true
  }

  required init?(coder: NSCoder) { nil }

  func apply(_ style: Style, words: JSON) {
    self.style = style
    glass.apply(style)
    label.font = style.font(.medium).withSize(style.font(.small).pointSize)
    label.textColor = style.palette.text
    label.text = Reader.string(words["newBelow"])
    arrow.tintColor = style.palette.text
    arrow.image = UIImage(
      systemName: "arrow.down",
      withConfiguration: UIImage.SymbolConfiguration(pointSize: style.font(.small).pointSize, weight: .semibold))
    accessibilityLabel = label.text
    setNeedsLayout()
  }

  var wanted: CGSize {
    let height = max(style?.space(44) ?? 44, 44)
    return CGSize(width: speaks ? ceil(label.intrinsicContentSize.width) + height + 12 : height, height: height)
  }

  override func point(inside point: CGPoint, with event: UIEvent?) -> Bool { bounds.insetBy(dx: -8, dy: -8).contains(point) }

  override func layoutSubviews() {
    super.layoutSubviews()
    glass.frame = bounds
    glass.round(bounds.height / 2)
    label.alpha = speaks ? 1 : 0
    if let style { arrow.tintColor = news && isBeside ? style.palette.accent : style.palette.text }
    label.frame = CGRect(x: bounds.height - 4, y: 0, width: max(bounds.width - bounds.height - 12, 0), height: bounds.height)
    arrow.frame = CGRect(x: 0, y: 0, width: bounds.height, height: bounds.height)
  }

  func show(_ on: Bool) {
    guard on != shown, let style else { return }
    shown = on
    isHidden = false
    let away = style.reduceMotion ? CGAffineTransform.identity : CGAffineTransform(translationX: 0, y: 12).scaledBy(x: 0.9, y: 0.9)
    if on { transform = away }
    Motion.spring(style, 0.34, damping: 0.8) {
      self.alpha = on ? 1 : 0
      self.transform = on ? .identity : away
    } done: { _ in
      if !self.shown { self.isHidden = true }
    }
  }
}

/// The page fades out under the composer instead of being cut off by it.
@MainActor
final class Veil: UIView {
  override class var layerClass: AnyClass { CAGradientLayer.self }

  /// Under the header it is the other way round.
  var fromTop = false
  /// How high the fading part is there, so that nothing is read between the
  /// clock and the battery.
  var fade: CGFloat = 0 { didSet { if fade != oldValue { setNeedsLayout() } } }

  override func layoutSubviews() {
    super.layoutSubviews()
    guard fromTop, fade > 0, bounds.height > 0, let gradient = layer as? CAGradientLayer else { return }
    CATransaction.begin()
    CATransaction.setDisableActions(true)
    gradient.locations = [0, NSNumber(value: Double(min(fade / bounds.height, 1))), 1]
    CATransaction.commit()
  }

  func apply(_ colour: UIColor) {
    isUserInteractionEnabled = false
    guard let gradient = layer as? CAGradientLayer else { return }
    gradient.colors = [0, 1, 1].map { colour.withAlphaComponent($0).cgColor }
    gradient.locations = [0, 0.65, 1]
    if fromTop {
      gradient.startPoint = CGPoint(x: 0.5, y: 1)
      gradient.endPoint = CGPoint(x: 0.5, y: 0)
      setNeedsLayout()
    }
  }
}
