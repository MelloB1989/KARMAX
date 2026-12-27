package expo.modules.chat

import android.content.Context
import android.graphics.Color
import android.util.TypedValue
import android.widget.TextView
import expo.modules.kotlin.AppContext
import expo.modules.kotlin.views.ExpoView

class ExpoChatView(context: Context, appContext: AppContext) : ExpoView(context, appContext) {
  val label = TextView(context).apply {
    setTextSize(TypedValue.COMPLEX_UNIT_SP, 17f)
    val pad = (20 * resources.displayMetrics.density).toInt()
    setPadding(pad, pad * 3, pad, pad)
  }

  init {
    addView(label, LayoutParams(LayoutParams.MATCH_PARENT, LayoutParams.MATCH_PARENT))
    paint(false)
  }

  fun paint(dark: Boolean) {
    setBackgroundColor(if (dark) Color.BLACK else Color.WHITE)
    label.setTextColor(if (dark) Color.WHITE else Color.BLACK)
  }
}
