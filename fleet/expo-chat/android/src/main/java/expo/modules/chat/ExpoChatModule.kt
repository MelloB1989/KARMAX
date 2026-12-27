package expo.modules.chat

import expo.modules.kotlin.modules.Module
import expo.modules.kotlin.modules.ModuleDefinition

class ExpoChatModule : Module() {
  override fun definition() = ModuleDefinition {
    Name("ExpoChat")

    View(ExpoChatView::class) {
      Prop("text") { view: ExpoChatView, text: String -> view.label.text = text }
      Prop("dark") { view: ExpoChatView, dark: Boolean -> view.paint(dark) }
    }
  }
}
