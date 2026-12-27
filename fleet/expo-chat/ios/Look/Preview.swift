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
  private let done: () -> Void

  init(url: URL, title: String, from: UIView?, done: @escaping () -> Void) {
    one = One(url: url, title: title)
    self.from = from
    self.done = done
  }

  func present(over root: UIViewController?) {
    var top = root
    while let next = top?.presentedViewController { top = next }
    let viewer = QLPreviewController()
    viewer.dataSource = self
    viewer.delegate = self
    guard let top else { return done() }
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
