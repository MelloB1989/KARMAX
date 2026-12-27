import ExpoModulesCore
import UIKit

/// Shows nothing yet.
final class KarmaxChatView: ExpoView {
  var rows: [[String]] = []
  var presence: [String: Any] = [:]
  var theme: [String: Any] = [:]
  var words: [String: String] = [:]
  var composer: [String: Any] = [:]
  var greeting: String?
  var starters: [[String: String]] = []
  var hasOlder = false
  var insets: [String: Double] = [:]

  let onSend = EventDispatcher()
  let onStop = EventDispatcher()
  let onAttach = EventDispatcher()
  let onAnswer = EventDispatcher()
  let onAction = EventDispatcher()
  let onLink = EventDispatcher()
  let onDraft = EventDispatcher()
  let onOlder = EventDispatcher()
  let onRetry = EventDispatcher()

  func update() {}
  func patch(id: String, from: Int, blocks: String, done: Bool) {}
  func scrollToEnd(animated: Bool) {}
  func focusField() {}
  func setDraft(_ text: String) {}
}
