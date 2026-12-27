import QuickLook
import UIKit

/// Shows one file with the phone's own viewer: pinch, share, print, and every kind of file
/// the phone knows. It grows out of the thumbnail and goes back there.
@MainActor
final class Preview: NSObject, QLPreviewControllerDataSource, QLPreviewControllerDelegate {
  private final class One: NSObject, QLPreviewItem {
    let previewItemURL: URL?
    let previewItemTitle: String?
    init(url: URL, title: String) {
      previewItemURL = url
      previewItemTitle = title
    }
  }

  private let one: One
  private weak var from: UIView?
  var done: () -> Void = {}
  private weak var viewer: QLPreviewController?
  private var waits = false

  /// On the screen, or about to be. The phone does not always say that it is gone.
  var isUp: Bool { waits || viewer?.presentingViewController != nil }

  init(url: URL, title: String, from: UIView?) {
    one = One(url: url, title: title)
    self.from = from
  }

  func present(over root: UIViewController?) {
    var top = root
    while let next = top?.presentedViewController {
      if next.isBeingDismissed {
        // A sheet that is just closing: nothing can come before it is gone.
        guard let closing = next.transitionCoordinator, !waits else { break }
        waits = true
        closing.animate(alongsideTransition: nil) { _ in
          DispatchQueue.main.async {
            self.present(over: root)
            self.waits = false
          }
        }
        return
      }
      top = next
    }
    guard let top else { return done() }
    let viewer = QLPreviewController()
    viewer.dataSource = self
    viewer.delegate = self
    self.viewer = viewer
    top.present(viewer, animated: true)
  }

  func numberOfPreviewItems(in controller: QLPreviewController) -> Int { 1 }

  func previewController(_ controller: QLPreviewController, previewItemAt index: Int) -> QLPreviewItem { one }

  func previewController(_ controller: QLPreviewController, transitionViewFor item: QLPreviewItem) -> UIView? {
    from?.window == nil ? nil : from
  }

  /// To draw on a picture would change the copy that is kept here.
  func previewController(_ controller: QLPreviewController, editingModeFor previewItem: QLPreviewItem) -> QLPreviewItemEditingMode {
    .disabled
  }

  func previewControllerDidDismiss(_ controller: QLPreviewController) { done() }
}
