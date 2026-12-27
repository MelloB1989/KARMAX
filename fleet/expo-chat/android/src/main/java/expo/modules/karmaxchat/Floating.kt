package expo.modules.karmaxchat

import android.annotation.SuppressLint
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.drawable.ColorDrawable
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
    figure.alpha = k
    greeting.alpha = k
  }

  companion object {
    private const val FIGURE = 112f
  }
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
    background = ripple(style, style.colors.raised, style.dp(24f))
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
  fun show(view: View, x: Float, y: Float) {
    val style = stage.style
    val column = stage.column().apply { setPadding(0, style.px(6f), 0, style.px(6f)) }
    val window = PopupWindow(stage.context)
    for ((name, act) in choices) {
      column.addView(
        stage.label(name, style.body).apply {
          gravity = Gravity.CENTER_VERTICAL
          minHeight = style.target
          minWidth = style.px(168f)
          setPadding(style.px(20f), style.px(10f), style.px(28f), style.px(10f))
          background = ripple(style, 0, 0f)
          accessibilityDelegate = AsButton
          setOnClickListener {
            window.dismiss()
            act()
          }
        },
        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
      )
    }
    val content = ScrollView(stage.context).apply {
      background = rounded(style.colors.raised, style.dp(18f))
      clipToOutline = true
      addView(column)
    }
    content.measure(0, 0)
    window.contentView = content
    window.width = content.measuredWidth
    window.height = ViewGroup.LayoutParams.WRAP_CONTENT
    window.isFocusable = true
    window.isOutsideTouchable = true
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
}
