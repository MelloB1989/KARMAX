import ExpoModulesCore
import UIKit

struct Key: Record {
  @Field var id = ""
  /// One letter, or `up`, `down`, `escape`.
  @Field var key = ""
  @Field var command = false
  /// What the list says that the system shows while Cmd is held.
  @Field var title = ""
}

/// Hears the keys of a hardware keyboard for all that is in it. The system tells them to whoever holds the
/// focus and to the views around it; when nobody does, this view holds it itself.
final class KeysView: ExpoView {
  let onKey = EventDispatcher()
  var keys: [Key] = []
  /// Those on the screen, the newest last: a sheet stands before the page, and its keys come first.
  private static let shown = NSHashTable<KeysView>.weakObjects()
  private static var count = 0
  private var order = 0
  private var isFront: Bool { !KeysView.shown.allObjects.contains { $0.order > order } }

  required init(appContext: AppContext? = nil) {
    super.init(appContext: appContext)
    let centre = NotificationCenter.default
    for name in [
      UITextField.textDidEndEditingNotification, UITextView.textDidEndEditingNotification, UIApplication.didBecomeActiveNotification,
    ] {
      centre.addObserver(self, selector: #selector(holdSoon), name: name, object: nil)
    }
  }

  override var canBecomeFirstResponder: Bool { true }

  override var keyCommands: [UIKeyCommand]? {
    keys.map { key in
      let input = ["up": UIKeyCommand.inputUpArrow, "down": UIKeyCommand.inputDownArrow, "escape": UIKeyCommand.inputEscape][key.key] ?? key.key
      let made = UIKeyCommand(
        title: key.title, action: #selector(pressed(_:)), input: input, modifierFlags: key.command ? .command : [], propertyList: key.id)
      // Without this the arrows of a view that holds the focus itself only move the focus.
      made.wantsPriorityOverSystemBehavior = !key.command && !isWriting
      return made
    }
  }

  private var isWriting: Bool {
    guard let one = holder(in: window) else { return false }
    return one is UITextInput
  }

  private func holder(in view: UIView?) -> UIView? {
    guard let view else { return nil }
    if view.isFirstResponder { return view }
    for one in view.subviews { if let found = holder(in: one) { return found } }
    return nil
  }

  @objc private func pressed(_ command: UIKeyCommand) {
    if let id = command.propertyList as? String { onKey(["id": id]) }
  }

  @objc private func holdSoon() {
    // The next field may be about to take it.
    DispatchQueue.main.async { [weak self] in self?.hold() }
  }

  /// Takes the focus only from nobody, or from the one behind it.
  func hold() {
    guard let window, !keys.isEmpty, isFront else { return }
    let now = holder(in: window)
    if now == nil || (now is KeysView && now !== self) { becomeFirstResponder() }
  }

  override func didMoveToWindow() {
    super.didMoveToWindow()
    if window != nil {
      KeysView.count += 1
      order = KeysView.count
      KeysView.shown.add(self)
      holdSoon()
    } else {
      KeysView.shown.remove(self)
      KeysView.shown.allObjects.forEach { $0.holdSoon() }
    }
  }
}

/// A right click, or a long press, on what is in it opens a menu of what one can do with it.
final class ActsView: ExpoView, UIContextMenuInteractionDelegate {
  let onAct = EventDispatcher()
  var acts: [String] = []

  required init(appContext: AppContext? = nil) {
    super.init(appContext: appContext)
    addInteraction(UIContextMenuInteraction(delegate: self))
  }

  func contextMenuInteraction(_ interaction: UIContextMenuInteraction, configurationForMenuAtLocation location: CGPoint)
    -> UIContextMenuConfiguration?
  {
    guard !acts.isEmpty else { return nil }
    let made = acts.enumerated().map { index, title in
      UIAction(title: title) { [weak self] _ in self?.onAct(["index": index]) }
    }
    return UIContextMenuConfiguration(identifier: nil, previewProvider: nil) { _ in UIMenu(children: made) }
  }
}
