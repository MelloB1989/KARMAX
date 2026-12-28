package expo.modules.karmaxchat

import android.annotation.SuppressLint
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Matrix
import android.graphics.Paint
import android.graphics.RadialGradient
import android.graphics.Shader
import android.graphics.drawable.ColorDrawable
import android.graphics.text.LineBreaker
import android.os.SystemClock
import android.text.TextPaint
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.LinearLayout
import android.widget.PopupWindow
import android.widget.ScrollView
import androidx.core.view.ViewCompat
import kotlin.math.ceil
import kotlin.math.max

/** The empty chat: the figure, a line, and what one could ask. */
@SuppressLint("ViewConstructor")
class EmptyView(private val stage: Stage, private val choose: (Starter) -> Unit) : ViewGroup(stage.context) {
  private val style = stage.style
  private val figure = FigureView(context)
  private val greeting = stage.label("", style.greeting).apply {
    gravity = Gravity.CENTER
    textAlignment = View.TEXT_ALIGNMENT_CENTER
    breakStrategy = LineBreaker.BREAK_STRATEGY_BALANCED
    ViewCompat.setAccessibilityHeading(this, true)
  }
  private val starters = stage.column()
  /** What the composer and the keyboard take at the bottom. */
  var foot = 0
    set(value) {
      if (field == value) return
      field = value
      if (width > 0) arrange()
    }

  init {
    clipChildren = false
    addView(figure)
    addView(greeting)
    addView(starters)
  }

  fun set(line: String?, all: List<Starter>) {
    greeting.text = line ?: ""
    starters.removeAllViews()
    all.forEachIndexed { i, starter ->
      starters.below(
        stage.label(starter.text, style.field).apply {
          gravity = Gravity.CENTER_VERTICAL
          minHeight = style.px(52f)
          setPadding(style.px(18f), style.px(14f), style.px(18f), style.px(14f))
          background = ripple(style, style.colors.surface, style.dp(style.theme.bubble))
          accessibilityDelegate = AsButton
          setOnClickListener { choose(starter) }
        },
        if (i == 0) 0 else style.px(8f)
      )
    }
    requestLayout()
  }

  fun presence(presence: Presence) = figure.set(style, presence, FIGURE)

  /** The middle and the size of the large figure, for the small one that comes from there. */
  fun figureAt() = floatArrayOf(
    width / 2f, figure.translationY + figure.height / 2f, style.dp(FIGURE) * figure.scaleX
  )

  private var began = 0L
  private val rise = Runnable { arrange() }

  fun appear() {
    animate().cancel()
    alpha = 1f
    figure.visibility = VISIBLE
    visibility = VISIBLE
    began = if (motionAllowed()) SystemClock.uptimeMillis() else 0L
  }

  /** It was there already: nothing rises again. */
  fun settle() {
    began = 0L
    if (width > 0) arrange()
  }

  /** The figure is taken over by the small one; the words just go. */
  fun leave() {
    figure.visibility = INVISIBLE
    animate().alpha(0f).setDuration(180).withEndAction { visibility = GONE }.start()
  }

  // The one glow there is: three soft lights that run into each other behind the figure.
  private val glow = Paint(Paint.ANTI_ALIAS_FLAG or Paint.DITHER_FLAG)
  private val lights = style.colors.aurora.map { color ->
    RadialGradient(
      0f, 0f, 1f,
      IntArray(STEPS) { i ->
        val d = i / (STEPS - 1f)
        color.faded(GLOW * (1 - d * d) * (1 - d * d))
      },
      null, Shader.TileMode.CLAMP
    )
  }
  private val place = Matrix()

  override fun dispatchDraw(canvas: Canvas) {
    val high = height - foot - starters.height.toFloat()
    glow.alpha = (255 * part(began, SystemClock.uptimeMillis(), 0, 700)).toInt()
    lights.forEachIndexed { i, light ->
      val at = PLACES.getOrNull(i) ?: return@forEachIndexed
      place.setScale(at[2] * width, at[3] * high)
      place.postTranslate(at[0] * width, at[1] * high)
      light.setLocalMatrix(place)
      glow.shader = light
      canvas.drawRect(0f, 0f, width.toFloat(), height.toFloat(), glow)
    }
    super.dispatchDraw(canvas)
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val inner = width - 2 * stage.side(width)
    val free = MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
    figure.measure(0, 0)
    greeting.measure(
      MeasureSpec.makeMeasureSpec(inner.coerceAtMost(style.px(320f * style.scale.coerceAtLeast(1f))), MeasureSpec.AT_MOST), free
    )
    starters.measure(exactly(inner), free)
    setMeasuredDimension(width, MeasureSpec.getSize(heightMeasureSpec))
  }

  override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
    for (view in arrayOf(figure, greeting, starters)) {
      val x = (width - view.measuredWidth) / 2
      view.layout(x, 0, x + view.measuredWidth, view.measuredHeight)
    }
    arrange()
  }

  /** Figure and line in the middle of what is free; when it gets narrow they step back. */
  private fun arrange() {
    val end = height - foot
    starters.translationY = (end - starters.height).toFloat()
    val disc = style.dp(FIGURE)
    val between = style.dp(44f)
    val need = disc + between + greeting.height
    val top = style.dp(28f)
    val room = end - starters.height - style.dp(20f) - top
    val y = top + max(0f, (room - need) * 0.5f)
    figure.translationY = y + disc / 2 - figure.height / 2f
    greeting.translationY = y + disc + between
    val k = ((room / need - 0.72f) / 0.28f).coerceIn(0f, 1f)
    val now = SystemClock.uptimeMillis()
    val up = spring(began, now, 0, 700)
    figure.translationY += style.dp(144f) * (1 - up)
    figure.scaleX = 0.72f + 0.28f * up
    figure.scaleY = figure.scaleX
    figure.alpha = k * part(began, now, 0, 240)
    val line = spring(began, now, 300, 420)
    greeting.translationY += style.dp(16f) * (1 - line)
    greeting.alpha = k * line.coerceIn(0f, 1f)
    for (i in 0 until starters.childCount) {
      val t = spring(began, now, 400 + 50 * i, 420)
      starters.getChildAt(i).translationY = style.dp(16f) * (1 - t)
      starters.getChildAt(i).alpha = t.coerceIn(0f, 1f)
    }
    invalidate()
    if (began != 0L && now - began < 900 + 50 * starters.childCount) {
      removeCallbacks(rise)
      postOnAnimation(rise)
    }
  }

  companion object {
    const val FIGURE = 112f

    private const val GLOW = 0.145f
    private const val STEPS = 13

    /** Centre and radii, in parts of the area of the greeting. */
    private val PLACES = arrayOf(
      floatArrayOf(0.24f, 0.46f, 0.52f, 0.38f),
      floatArrayOf(0.56f, 0.34f, 0.56f, 0.32f),
      floatArrayOf(0.80f, 0.54f, 0.46f, 0.36f)
    )
  }
}

/**
 * The top of what floats over the page and has its place at `top`: above the `buttons` in the page
 * that stand there, not on them.
 */
fun clearOf(top: Float, high: Float, gap: Float, buttons: List<ClosedFloatingPointRange<Float>>): Float =
  buttons.sortedByDescending { it.endInclusive }.fold(top) { now, at ->
    if (now < at.endInclusive && now + high > at.start) at.start - gap - high else now
  }

/** The way back to the end; with a word when something new stands there. */
@SuppressLint("ViewConstructor")
class BelowButton(private val stage: Stage, go: () -> Unit) : View(stage.context) {
  private val style = stage.style
  private val words = TextPaint(style.fact.paint).also { it.color = style.colors.text }
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private var fresh = false
  private var on = false

  init {
    visibility = INVISIBLE
    alpha = 0f
    contentDescription = stage.words["newBelow"]
    accessibilityDelegate = AsButton
    // A tone of its own and an edge: it also floats over cards.
    background = android.graphics.drawable.InsetDrawable(
      android.graphics.drawable.RippleDrawable(
        android.content.res.ColorStateList.valueOf(style.colors.text.faded(0.10f)),
        rounded(mix(style.colors.raised, style.colors.text, if (style.dark) 0.12f else 0f), style.dp(24f)).apply {
          setStroke(style.hairline, style.colors.text.faded(if (style.dark) 0.22f else 0.14f))
        },
        null
      ),
      style.px(4f)
    )
    elevation = style.dp(if (style.dark) 2f else 4f)
    setOnClickListener { go() }
  }

  fun set(on: Boolean, fresh: Boolean) {
    if (this.fresh != fresh) {
      this.fresh = fresh
      requestLayout()
      invalidate()
    }
    if (this.on == on) return
    this.on = on
    if (on) {
      visibility = VISIBLE
      scaleX = 0.85f
      scaleY = 0.85f
    }
    animate().alpha(if (on) 1f else 0f).scaleX(if (on) 1f else 0.85f).scaleY(if (on) 1f else 0.85f)
      .setDuration(if (motionAllowed()) 180 else 0).setInterpolator(ChatView.EASE)
      .withEndAction { if (!this.on) visibility = INVISIBLE }.start()
  }

  private val arrow get() = style.dp(6f)

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val high = max(style.target, style.fact.lineHeight + style.px(20f))
    val wide = if (!fresh) high else {
      ceil(words.measureText(stage.words["newBelow"])).toInt() + style.px(56f)
    }
    setMeasuredDimension(wide, high)
  }

  override fun onDraw(canvas: Canvas) {
    var x = width / 2f
    val y = height / 2f
    if (fresh) {
      canvas.drawText(stage.words["newBelow"], style.dp(38f), y + words.textSize * 0.35f, words)
      x = style.dp(23f)
    }
    val s = arrow
    line(paint, style.colors.text, style.dp(1.75f))
    canvas.drawLine(x, y - s, x, y + s, paint)
    canvas.drawLine(x - s * 0.8f, y + s * 0.2f, x, y + s, paint)
    canvas.drawLine(x + s * 0.8f, y + s * 0.2f, x, y + s, paint)
  }
}

/** What one can do with a text, beside the finger. */
class Menu(private val stage: Stage, private val choices: List<Pair<String, () -> Unit>>) {
  fun show(view: View, x: Float, y: Float) = popup(stage, view, x, y) { column, close ->
    for ((name, act) in choices) {
      column.below(
        stage.menuRow(name, null, null) {
          close()
          act()
        }
      )
    }
  }
}

fun Stage.menuHead(text: String) = label(text, style.fact).apply {
  setPadding(style.px(20f), style.px(10f), style.px(20f), style.px(4f))
  ViewCompat.setAccessibilityHeading(this, true)
}

/** `on` null: something to do, not something to choose. */
fun Stage.menuRow(name: String, note: String?, on: Boolean?, tap: () -> Unit) = LinearLayout(context).apply {
  gravity = Gravity.CENTER_VERTICAL
  minimumHeight = style.target
  minimumWidth = style.px(168f)
  setPadding(style.px(20f), style.px(10f), style.px(20f), style.px(10f))
  background = ripple(style, 0, 0f)
  isSelected = on == true
  contentDescription = listOfNotNull(name, note).joinToString(". ")
  accessibilityDelegate = AsButton
  setOnClickListener { tap() }
  addView(
    column().apply {
      below(label(name, style.field))
      if (note != null) below(label(note, style.fact))
    },
    LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
  )
  if (on != null) {
    addView(
      DoneMark(this@menuRow, 0L, style.colors.accent).also { if (!on) it.visibility = View.INVISIBLE },
      LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        .also { it.marginStart = style.px(16f) }
    )
  }
}

fun popup(stage: Stage, view: View, x: Float, y: Float, fill: (LinearLayout, () -> Unit) -> Unit) {
  val style = stage.style
  val column = stage.column().apply { setPadding(0, style.px(6f), 0, style.px(6f)) }
  val window = PopupWindow(stage.context)
  fill(column) { window.dismiss() }
  stage.menu = window
  window.setOnDismissListener { stage.menu = null }
  val content = ScrollView(stage.context).apply {
    background = rounded(style.colors.raised, style.dp(18f))
    clipToOutline = true
    addView(column)
  }
  val frame = view.rootView
  val free = View.MeasureSpec.makeMeasureSpec(0, View.MeasureSpec.UNSPECIFIED)
  // A row shares its width by weight, so ask the widest first.
  content.measure(free, free)
  val wide = content.measuredWidth.coerceIn(style.px(200f), max(style.px(200f), frame.width - style.px(48f)))
  content.measure(exactly(wide), View.MeasureSpec.makeMeasureSpec((frame.height * 0.7f).toInt(), View.MeasureSpec.AT_MOST))
  window.contentView = content
  window.width = wide
  window.height = content.measuredHeight
  window.isFocusable = true
  window.isOutsideTouchable = true
  // The keyboard stays as it is.
  window.inputMethodMode = PopupWindow.INPUT_METHOD_NOT_NEEDED
  window.elevation = style.dp(12f)
  window.setBackgroundDrawable(ColorDrawable(Color.TRANSPARENT))
  val spot = IntArray(2)
  view.getLocationInWindow(spot)
  val root = view.rootView
  val margin = style.px(12f)
  val left = (spot[0] + x - content.measuredWidth / 2f).toInt()
    .coerceIn(margin, max(margin, root.width - content.measuredWidth - margin))
  // Above the finger, where the hand does not cover it; below when there is no room.
  val above = (spot[1] + y - content.measuredHeight - style.dp(16f)).toInt()
  val top = if (above > style.px(48f)) above else (spot[1] + y + style.dp(20f)).toInt()
  window.showAtLocation(view, Gravity.NO_GRAVITY, left, top)
  if (motionAllowed()) {
    content.pivotX = (spot[0] + x - left).coerceIn(0f, content.measuredWidth.toFloat())
    content.pivotY = if (above > style.px(48f)) content.measuredHeight.toFloat() else 0f
    content.scaleX = 0.8f
    content.scaleY = 0.8f
    content.alpha = 0f
    content.animate().scaleX(1f).scaleY(1f).alpha(1f).setDuration(170).setInterpolator(ChatView.EASE).start()
  }
}
