package expo.modules.karmaxchat

import android.content.res.ColorStateList
import android.graphics.Canvas
import android.graphics.Paint
import android.graphics.Path
import android.graphics.RectF
import android.graphics.Typeface
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.os.Build
import android.util.TypedValue
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.View
import android.view.ViewGroup
import android.widget.LinearLayout
import android.widget.TextView
import androidx.core.widget.TextViewCompat

fun rounded(color: Int, radius: Float): GradientDrawable = GradientDrawable().apply {
  setColor(color)
  cornerRadius = radius
}

/** A ground that answers to the finger, in the colour of the text on it. */
fun ripple(style: Style, color: Int, radius: Float, ink: Int = style.colors.text): Drawable = RippleDrawable(
  ColorStateList.valueOf(ink.faded(0.10f)),
  if (color == 0) null else rounded(color, radius),
  rounded(-1, radius)
)

fun TextView.dress(style: TextStyle) {
  setTextSize(TypedValue.COMPLEX_UNIT_PX, style.paint.textSize)
  setTextColor(style.paint.color)
  typeface = style.paint.typeface
  letterSpacing = style.paint.letterSpacing
  fontFeatureSettings = style.paint.fontFeatureSettings
  includeFontPadding = false
  if (Build.VERSION.SDK_INT >= 28) isFallbackLineSpacing = false
  TextViewCompat.setLineHeight(this, style.lineHeight)
}

fun Stage.label(text: String, look: TextStyle, color: Int = look.paint.color) = TextView(context).apply {
  dress(look)
  setTextColor(color)
  this.text = text
  textAlignment = View.TEXT_ALIGNMENT_VIEW_START
}

fun Stage.column() = LinearLayout(context).apply { orientation = LinearLayout.VERTICAL }

/** Adds below what is there, as wide as the column. */
fun LinearLayout.below(view: View, gap: Int = 0) {
  addView(
    view,
    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
      .also { it.topMargin = gap }
  )
}

/** Main: filled with the accent. The other: only a tone deeper than its ground. */
fun Stage.button(text: String, main: Boolean, tap: () -> Unit) = TextView(context).apply {
  val color = if (main) style.colors.onAccent else style.colors.text
  dress(style.medium)
  setTextColor(color)
  this.text = text
  gravity = Gravity.CENTER
  minHeight = style.target
  setPadding(style.px(18f), style.px(11f), style.px(18f), style.px(11f))
  background = ripple(style, if (main) style.colors.accent else style.colors.surface, style.dp(24f), color)
  isClickable = true
  accessibilityDelegate = AsButton
  setOnClickListener { tap() }
}

object AsButton : View.AccessibilityDelegate() {
  override fun onInitializeAccessibilityNodeInfo(
    host: View, info: android.view.accessibility.AccessibilityNodeInfo
  ) {
    super.onInitializeAccessibilityNodeInfo(host, info)
    info.className = "android.widget.Button"
  }
}

fun View.confirmed() {
  performHapticFeedback(
    if (Build.VERSION.SDK_INT >= 30) HapticFeedbackConstants.CONFIRM else HapticFeedbackConstants.VIRTUAL_KEY
  )
}

/** The mark of an option: round for one of many, square for several; it fills when chosen. */
class MarkView(private val stage: Stage, private val square: Boolean) : View(stage.context) {
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val box = RectF()
  private val path = Path()
  private var amount = 0f

  init {
    importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
  }

  var on = false
    private set

  fun set(value: Boolean, animate: Boolean) {
    on = value
    if (!animate || !motionAllowed()) amount = if (value) 1f else 0f
    invalidate()
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val size = (stage.style.body.paint.textSize * 1.4f).toInt()
    setMeasuredDimension(size, size)
  }

  override fun onDraw(canvas: Canvas) {
    val c = stage.style.colors
    val goal = if (on) 1f else 0f
    val left = goal - amount
    if (left != 0f) {
      amount = if (kotlin.math.abs(left) < 0.03f) goal else amount + left * 0.3f
      postInvalidateOnAnimation()
    }
    val s = width.toFloat()
    val inset = stage.style.dp(1.5f)
    box.set(inset, inset, s - inset, s - inset)
    val r = if (square) s * 0.3f else s / 2
    line(paint, mix(c.muted, c.accent, amount), stage.style.dp(1.5f))
    canvas.drawRoundRect(box, r, r, paint)
    paint.style = Paint.Style.FILL
    if (amount > 0f) {
      val k = amount
      canvas.save()
      canvas.scale(0.6f + 0.4f * k, 0.6f + 0.4f * k, s / 2, s / 2)
      paint.color = c.accent.faded(k)
      canvas.drawRoundRect(box, r, r, paint)
      tick(path, box)
      line(paint, c.onAccent.faded(k), s * 0.1f)
      canvas.drawPath(path, paint)
      paint.style = Paint.Style.FILL
      canvas.restore()
    }
  }
}

/** A tick that is green for a moment and then as quiet as the words beside it. */
class DoneMark(private val stage: Stage, private val fresh: Long, private val rest: Int = stage.style.colors.muted) : View(stage.context) {
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val path = Path()
  private val box = RectF()

  init {
    importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val size = (stage.style.body.paint.textSize * 1.25f).toInt()
    setMeasuredDimension(size, size)
  }

  override fun onDraw(canvas: Canvas) {
    val age = if (fresh == 0L) 1e6f else (android.os.SystemClock.uptimeMillis() - fresh) / 1000f
    val quiet = ((age - 2.2f) / 0.8f).coerceIn(0f, 1f)
    box.set(0f, 0f, width.toFloat(), height.toFloat())
    tick(path, box)
    line(paint, mix(stage.style.colors.done, rest, quiet), width * 0.11f)
    canvas.drawPath(path, paint)
    if (quiet < 1f) postInvalidateDelayed(if (age < 2.2f) 200 else 16)
  }
}
