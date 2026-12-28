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
  private val mark = TickMark()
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
    line(paint, mix(stage.style.colors.done, rest, quiet), width * 0.11f)
    val written = if (motionAllowed()) ((age - 0.16f) / 0.3f).coerceIn(0f, 1f) else 1f
    mark.draw(canvas, box, paint, written)
    if (quiet < 1f) postInvalidateDelayed(if (written == 1f && age < 2.2f) 200 else 0)
  }
}

/** A circled exclamation mark. */
fun alert(canvas: Canvas, x: Float, y: Float, radius: Float, paint: Paint, color: Int) {
  val stroke = radius * 0.22f
  line(paint, color, stroke)
  canvas.drawCircle(x, y, radius - stroke / 2, paint)
  canvas.drawLine(x, y - radius * 0.46f, x, y + radius * 0.08f, paint)
  paint.style = Paint.Style.FILL
  canvas.drawCircle(x, y + radius * 0.46f, stroke * 0.62f, paint)
}

@android.annotation.SuppressLint("ViewConstructor")
class AlertMark(private val stage: Stage) : View(stage.context) {
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)

  init {
    importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val size = (stage.style.body.paint.textSize * 1.1f).toInt()
    setMeasuredDimension(size, size)
  }

  override fun onDraw(canvas: Canvas) =
    alert(canvas, width / 2f, height / 2f, width / 2f, paint, stage.style.colors.broken)
}

/** A row that fills with a colour from where it was touched. */
class FillLine(private val stage: Stage, private val radius: Float) : LinearLayout(stage.context) {
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val clip = Path()
  private var x0 = -1f
  private var y0 = 0f
  private var since = 0L
  private var on = false

  init {
    setWillNotDraw(false)
  }

  override fun dispatchTouchEvent(event: android.view.MotionEvent): Boolean {
    if (event.actionMasked == android.view.MotionEvent.ACTION_DOWN) {
      x0 = event.x
      y0 = event.y
    }
    return super.dispatchTouchEvent(event)
  }

  fun set(on: Boolean, animate: Boolean) {
    this.on = on
    since = if (animate) android.os.SystemClock.uptimeMillis() else 0L
    invalidate()
  }

  override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
    clip.rewind()
    clip.addRoundRect(0f, 0f, w.toFloat(), h.toFloat(), radius, radius, Path.Direction.CW)
  }

  override fun onDraw(canvas: Canvas) {
    val now = android.os.SystemClock.uptimeMillis()
    val t = if (on) spring(since, now, 0, 480).coerceAtMost(1f) else 1 - part(since, now, 0, 180)
    if (since != 0L && now - since < 500) postInvalidateOnAnimation()
    if (t <= 0f) return
    val x = if (x0 < 0) width / 2f else x0
    val y = if (x0 < 0) height / 2f else y0
    paint.color = stage.style.colors.added
    if (on) {
      val far = kotlin.math.hypot(maxOf(x, width - x), maxOf(y, height - y))
      canvas.save()
      canvas.clipPath(clip)
      canvas.drawCircle(x, y, far * t, paint)
      canvas.restore()
    } else {
      paint.color = stage.style.colors.added.faded(t)
      canvas.drawPath(clip, paint)
    }
  }
}

/** The old words; the line goes through them as a hand would draw it, line after line. */
@android.annotation.SuppressLint("ViewConstructor", "AppCompatCustomView")
class StruckText(private val stage: Stage, words: String, private val since: Long) : TextView(stage.context) {
  private val stroke = Paint(Paint.ANTI_ALIAS_FLAG)

  init {
    dress(stage.style.card)
    setTextColor(stage.style.colors.muted)
    text = words
    textAlignment = TEXT_ALIGNMENT_VIEW_START
  }

  override fun onDraw(canvas: Canvas) {
    super.onDraw(canvas)
    val layout = layout ?: return
    val now = android.os.SystemClock.uptimeMillis()
    val t = part(since, now, 360, 400).let { it * it * (3 - 2 * it) }
    var left = t * (0 until layout.lineCount).sumOf { layout.getLineMax(it).toDouble() }.toFloat()
    stroke.color = stage.style.colors.muted.faded(0.7f)
    stroke.strokeWidth = maxOf(stage.style.dp(1f), textSize * 0.06f)
    for (i in 0 until layout.lineCount) {
      if (left <= 0f) break
      val wide = layout.getLineMax(i)
      val y = layout.getLineBaseline(i) - textSize * 0.3f
      val part = minOf(left, wide)
      if (layout.getParagraphDirection(i) == android.text.Layout.DIR_RIGHT_TO_LEFT) {
        canvas.drawLine(layout.getLineRight(i) - part, y, layout.getLineRight(i), y, stroke)
      } else {
        canvas.drawLine(layout.getLineLeft(i), y, layout.getLineLeft(i) + part, y, stroke)
      }
      left -= wide
    }
    if (t < 1f) postInvalidateOnAnimation()
  }
}

/** The new words, uncovered from the side one begins to read. */
class Uncovered(private val stage: Stage, private val since: Long) : LinearLayout(stage.context) {
  init {
    orientation = VERTICAL
  }

  override fun draw(canvas: Canvas) {
    val t = spring(since, android.os.SystemClock.uptimeMillis(), 720, 440)
    if (t >= 1f && android.os.SystemClock.uptimeMillis() - since > 1160) return super.draw(canvas)
    postInvalidateOnAnimation()
    if (t <= 0f) return
    val wide = width * t.coerceAtMost(1f)
    canvas.save()
    if (layoutDirection == LAYOUT_DIRECTION_RTL) canvas.clipRect(width - wide, 0f, width.toFloat(), height.toFloat())
    else canvas.clipRect(0f, 0f, wide, height.toFloat())
    super.draw(canvas)
    canvas.restore()
  }
}

class ButtonPlace(val box: RectF, val label: String, val main: Boolean)

/** What the button of a card becomes when the thing is done: a pill, a circle, a quiet mark with a note. */
@android.annotation.SuppressLint("ViewConstructor")
class DoneLine(
  private val stage: Stage, words: String, private val since: Long, private val buttons: List<ButtonPlace>?
) : ViewGroup(stage.context) {
  private val style = stage.style
  private val note = stage.label(words, style.card, style.colors.muted)
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val mark = TickMark()
  private val box = RectF()
  private val small get() = style.dp(28f)

  init {
    setWillNotDraw(false)
    addView(note)
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    note.measure(
      MeasureSpec.makeMeasureSpec((width - small - style.dp(12f)).toInt(), MeasureSpec.AT_MOST),
      MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
    )
    setMeasuredDimension(width, maxOf(style.target, note.measuredHeight))
  }

  override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
    val x = (small + style.dp(12f)).toInt()
    val y = (height - note.measuredHeight) / 2
    if (layoutDirection == LAYOUT_DIRECTION_RTL) {
      note.layout(width - x - note.measuredWidth, y, width - x, y + note.measuredHeight)
    } else {
      note.layout(x, y, x + note.measuredWidth, y + note.measuredHeight)
    }
  }

  private val words = android.text.TextPaint(style.medium.paint)

  /** A button as it was, on its way out. */
  private fun button(canvas: Canvas, box: RectF, label: String, ground: Int, ink: Int, alpha: Float) {
    val r = minOf(style.dp(24f), box.height() / 2)
    if (ground != 0) {
      paint.style = Paint.Style.FILL
      paint.color = ground.faded(alpha)
      canvas.drawRoundRect(box, r, r, paint)
    }
    words.color = ink.faded(alpha)
    val text = android.text.TextUtils.ellipsize(
      label, words, maxOf(0f, box.width() - r), android.text.TextUtils.TruncateAt.END
    ).toString()
    canvas.drawText(
      text, box.centerX() - words.measureText(text) / 2, box.centerY() + words.textSize * 0.35f, words
    )
  }

  override fun onDraw(canvas: Canvas) {
    val now = android.os.SystemClock.uptimeMillis()
    val c = style.colors
    val shrink = spring(since, now, 520, 420)
    val quiet = part(since, now, 1200, 500)
    val turn = part(since, now, 0, 180)
    note.alpha = part(since, now, 740, 260)
    val main = buttons?.firstOrNull { it.main }?.box
    val grown = if (main == null) 1f else spring(since, now, 0, 340)
    val gone = part(since, now, 0, 180)
    if (gone < 1f) buttons?.forEach { if (!it.main) button(canvas, it.box, it.label, c.surface, c.text, 1 - gone) }
    val full = main?.height()?.coerceAtMost(height.toFloat()) ?: style.target.toFloat()
    val wide = lerp(lerp(main?.width() ?: 0f, width.toFloat(), grown), small, shrink)
    val high = lerp(full, small, shrink)
    val right = layoutDirection == LAYOUT_DIRECTION_RTL
    val x = if (right) lerp(main?.left ?: 0f, width - wide, grown) else (main?.left ?: 0f) * (1 - grown)
    val y = lerp(main?.centerY() ?: 0f, height / 2f, grown)
    box.set(x, y - high / 2, x + wide, y + high / 2)
    paint.style = Paint.Style.FILL
    paint.color = mix(mix(c.accent, c.done, turn), c.added, quiet)
    canvas.drawRoundRect(box, high / 2, high / 2, paint)
    if (gone < 1f) buttons?.firstOrNull { it.main }?.let { button(canvas, box, it.label, 0, c.onAccent, 1 - gone) }
    val s = lerp(style.dp(12f), style.dp(10f), shrink)
    val mx = box.centerX()
    val my = box.centerY()
    box.set(mx - s, my - s, mx + s, my + s)
    line(paint, mix(c.background, c.onAdded, quiet), style.dp(2f))
    mark.draw(canvas, box, paint, part(since, now, 160, 260))
    if (since != 0L && now - since < 1750) postInvalidateOnAnimation()
  }
}

/** One quiet word that rolls when it changes. */
@android.annotation.SuppressLint("ViewConstructor")
class RollLabel(private val stage: Stage, private val look: TextStyle) : View(stage.context) {
  private val roll = Roll()
  private val paint = android.text.TextPaint(look.paint)
  private val pad = stage.style.px(12f)
  val text get() = roll.text

  fun set(next: String) {
    if (next == roll.text) return
    roll.set(next, roll.text.isNotEmpty() && isAttachedToWindow)
    contentDescription = next
    requestLayout()
    invalidate()
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) = setMeasuredDimension(
    resolveSize(maxOf(stage.style.target, kotlin.math.ceil(paint.measureText(roll.text)).toInt() + 2 * pad + 1), widthMeasureSpec),
    MeasureSpec.getSize(heightMeasureSpec)
  )

  override fun onDraw(canvas: Canvas) {
    val more = roll.draw(
      canvas, paint, pad.toFloat(), height / 2f + paint.textSize * 0.35f, look.lineHeight.toFloat(),
      (width - 2 * pad).toFloat()
    )
    if (more) postInvalidateOnAnimation()
  }
}

/** Nothing of it can be seen. The short way to ask is only there since Android 11. */
fun Canvas.isOutside(left: Float, top: Float, right: Float, bottom: Float): Boolean =
  if (android.os.Build.VERSION.SDK_INT >= 30) {
    quickReject(left, top, right, bottom)
  } else {
    @Suppress("DEPRECATION")
    quickReject(left, top, right, bottom, Canvas.EdgeType.AA)
  }
