import ExpoModulesCore
import UIKit

/// Tells how far the window's own buttons reach in from its left edge, where iPadOS puts them on the
/// page (from iPadOS 26, in a window that is not the whole screen). It is laid behind a bar, as large
/// as that; nothing is drawn and nothing is touched. The contract is src/corner.tsx.
final class CornerView: ExpoView {
  let onCorner = EventDispatcher()
  private var told: CGFloat = 0
  private var asked = false

  required init(appContext: AppContext? = nil) {
    super.init(appContext: appContext)
    isUserInteractionEnabled = false
    // The window may get its buttons, or lose them, without a new size for this view.
    NotificationCenter.default.addObserver(
      self, selector: #selector(askSoon), name: UIApplication.didBecomeActiveNotification, object: nil)
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    askSoon()
  }

  override func safeAreaInsetsDidChange() {
    super.safeAreaInsetsDidChange()
    askSoon()
  }

  override func didMoveToWindow() {
    super.didMoveToWindow()
    askSoon()
  }

  /// After this turn: the window's insets are right only when all of it has its place.
  @objc private func askSoon() {
    guard !asked else { return }
    asked = true
    DispatchQueue.main.async { [weak self] in
      guard let self else { return }
      self.asked = false
      self.tell()
    }
  }

  private func tell() {
    guard let window else { return }
    let now = CornerView.reach(in: window, over: convert(bounds, to: window)).rounded(.up)
    guard now != told else { return }
    told = now
    onCorner(["left": Double(now)])
  }

  private static func reach(in window: UIWindow, over bar: CGRect) -> CGFloat {
    #if compiler(>=6.2)
      if #available(iOS 26.0, *) {
        let plain = window.safeAreaInsets
        let left = window.edgeInsets(for: .safeArea(cornerAdaptation: .horizontal)).left
        let foot = window.edgeInsets(for: .safeArea(cornerAdaptation: .vertical)).top
        // Nothing is in the corner, or the bar begins below it.
        guard left > plain.left, bar.minY < foot else { return 0 }
        return max(0, left - bar.minX)
      }
    #endif
    return 0
  }
}
