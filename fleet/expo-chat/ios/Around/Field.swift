import UIKit

/// A text field that grows with what is in it, up to a number of lines, and
/// then scrolls.
@MainActor
final class Field: UITextView {
  private let hint = UILabel()
  private let listener = Listener()
  private var style: Style?
  var maxLines: CGFloat = 6
  var onChange: (() -> Void)?
  var onFocus: ((Bool) -> Void)?
  var onReturn: (() -> Void)?

  init() {
    // The old text system: its size is right at once, while one types.
    let storage = NSTextStorage(), manager = NSLayoutManager()
    let container = NSTextContainer(size: CGSize(width: 0, height: CGFloat.greatestFiniteMagnitude))
    container.widthTracksTextView = true
    storage.addLayoutManager(manager)
    manager.addTextContainer(container)
    super.init(frame: .zero, textContainer: container)
    self.storage = storage
    backgroundColor = .clear
    textContainer.lineFragmentPadding = 0
    textContainerInset = .zero
    contentInsetAdjustmentBehavior = .never
    showsHorizontalScrollIndicator = false
    scrollsToTop = false
    listener.field = self
    delegate = listener
    hint.numberOfLines = 1
    hint.lineBreakMode = .byTruncatingTail
    hint.isAccessibilityElement = false
    addSubview(hint)
  }

  /// A text container does not hold its storage.
  private var storage: NSTextStorage?

  required init?(coder: NSCoder) { nil }

  func apply(_ style: Style, hint words: String) {
    self.style = style
    font = style.font(.body)
    textColor = style.palette.text
    tintColor = style.palette.accent
    hint.font = font
    hint.textColor = style.palette.muted
    hint.text = words
    accessibilityLabel = words
    let keys: UIKeyboardAppearance = style.isDark ? .dark : .light
    if keyboardAppearance != keys {
      keyboardAppearance = keys
      if isFirstResponder { reloadInputViews() }
    }
    let pad = ((style.line(.tight) - (font?.lineHeight ?? 20)) / 2).rounded()
    textContainerInset = UIEdgeInsets(top: pad, left: 0, bottom: pad, right: 0)
    refresh()
  }

  func set(_ new: String) {
    text = new
    refresh()
    selectedRange = NSRange(location: (new as NSString).length, length: 0)
  }

  func wanted(_ width: CGFloat) -> CGFloat {
    let one = font?.lineHeight ?? 20
    let pad = textContainerInset.top + textContainerInset.bottom
    let natural = ceil(sizeThatFits(CGSize(width: width, height: .greatestFiniteMagnitude)).height)
    return min(max(natural, ceil(one + pad)), ceil(one * maxLines + pad))
  }

  private func refresh() {
    hint.isHidden = !text.isEmpty
    setNeedsLayout()
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    hint.frame = CGRect(x: 0, y: textContainerInset.top, width: bounds.width, height: font?.lineHeight ?? 20)
  }

  fileprivate func changed() {
    refresh()
    onChange?()
  }

  override var keyCommands: [UIKeyCommand]? {
    guard onReturn != nil else { return nil }
    let send = UIKeyCommand(input: "\r", modifierFlags: .command, action: #selector(returned))
    send.wantsPriorityOverSystemBehavior = true
    return [send]
  }

  @objc private func returned() { onReturn?() }
}

/// Not the field itself: a library that puts its own delegate before this one
/// (react-native-keyboard-controller) hands on what it does not know, and a field
/// that is its own delegate would get its own calls back for ever.
@MainActor
private final class Listener: NSObject, UITextViewDelegate {
  weak var field: Field?
  func textViewDidChange(_ textView: UITextView) { field?.changed() }
  func textViewDidBeginEditing(_ textView: UITextView) { field?.onFocus?(true) }
  func textViewDidEndEditing(_ textView: UITextView) { field?.onFocus?(false) }
}
