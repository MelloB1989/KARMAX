package expo.modules.karmaxchat

import android.annotation.SuppressLint
import android.graphics.Canvas
import android.graphics.Paint
import android.os.SystemClock
import android.text.Editable
import android.text.InputType
import android.text.TextWatcher
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.LinearLayout
import androidx.core.view.ViewCompat
import kotlin.math.roundToInt

/**
 * A card in the conversation. When what it says changes, it goes from its old height to the
 * new one, and the new content fades in, so that nothing around it jumps.
 */
@SuppressLint("ViewConstructor")
abstract class CardRowView(protected val stage: Stage) : FrameLayout(stage.context), RowView {
  protected val style = stage.style
  private var key: String? = null
  private var gap = 0
  private var from = 0
  private var since = 0L
  private var content: View? = null

  init {
    clipChildren = true
  }

  protected fun show(row: Row, content: View, animate: Boolean) {
    val same = key == row.key
    key = row.key
    gap = row.place.gap
    since = 0L
    if (same && animate && height > 0 && motionAllowed()) {
      from = height
      since = SystemClock.uptimeMillis()
      content.alpha = 0f
      content.animate().alpha(1f).setDuration(220).setStartDelay(90).start()
    }
    removeAllViews()
    this.content = content
    addView(content)
    requestLayout()
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val view = content ?: return setMeasuredDimension(width, 0)
    view.measure(exactly(width - 2 * stage.side(width)), MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED))
    var height = gap + view.measuredHeight
    if (since != 0L) {
      val t = ((SystemClock.uptimeMillis() - since) / 300f).coerceIn(0f, 1f)
      if (t < 1f) {
        val k = 1 - (1 - t) * (1 - t) * (1 - t)
        height = lerp(from.toFloat(), height.toFloat(), k).roundToInt()
        postOnAnimation(::requestLayout)
      } else {
        since = 0L
      }
    }
    setMeasuredDimension(width, height)
  }

  override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
    val view = content ?: return
    val side = stage.side(width)
    view.layout(side, gap, side + view.measuredWidth, gap + view.measuredHeight)
  }

  protected fun ground(): LinearLayout = stage.column().apply {
    background = rounded(style.colors.raised, style.dp(style.theme.card))
    val p = style.px(18f)
    setPadding(p, p, p, p)
  }
}

/** A question: large rows to choose from; answered, it is folded to what was chosen. */
@SuppressLint("ViewConstructor")
class AskRowView(stage: Stage) : CardRowView(stage) {
  private var row: Row.Ask? = null
  private var send: View? = null

  override fun bind(row: Row) {
    row as Row.Ask
    val old = this.row
    if (old?.ask == row.ask && old.place == row.place) return
    this.row = row
    val ask = row.ask
    val content = when {
      ask.answered != null -> folded(ask, ask.answered)
      ask.state == Item.Ask.State.CLOSED -> closed(ask)
      else -> open(ask)
    }
    show(row, content, true)
  }

  private fun picks(ask: Item.Ask) = stage.picks.getOrPut(ask.id) { Picks(ask.questions.size) }

  private fun open(ask: Item.Ask): View {
    val card = ground()
    val picks = picks(ask)
    val busy = ask.state == Item.Ask.State.BUSY
    ask.questions.forEachIndexed { q, question ->
      if (question.header != null) {
        card.below(stage.label(question.header, style.factMedium), if (q == 0) 0 else style.px(26f))
      }
      val title = stage.label(question.text, style.headings[2])
      ViewCompat.setAccessibilityHeading(title, true)
      card.below(title, style.px(if (question.header != null) 4f else if (q == 0) 0f else 26f))
      val marks = ArrayList<Pair<MarkView, View>>()
      question.options.forEachIndexed { i, option ->
        val mark = MarkView(stage, question.multi)
        mark.set(i in picks.choices[q], false)
        val line = LinearLayout(context).apply {
          gravity = Gravity.CENTER_VERTICAL
          minimumHeight = style.px(56f)
          setPadding(style.px(16f), style.px(11f), style.px(14f), style.px(11f))
          background = ripple(style, style.colors.surface, style.dp(16f))
          isClickable = !busy
          addView(
            stage.column().apply {
              below(stage.label(option.label, style.medium))
              if (option.about != null) below(stage.label(option.about, style.fact), style.px(1f))
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
          )
          addView(
            mark,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
              .also { it.marginStart = style.px(12f) }
          )
          contentDescription = listOfNotNull(option.label, option.about).joinToString(". ")
        }
        line.accessibilityDelegate = object : View.AccessibilityDelegate() {
          override fun onInitializeAccessibilityNodeInfo(
            host: View, info: android.view.accessibility.AccessibilityNodeInfo
          ) {
            super.onInitializeAccessibilityNodeInfo(host, info)
            info.className = if (question.multi) "android.widget.CheckBox" else "android.widget.RadioButton"
            info.isCheckable = true
            info.isChecked = mark.on
          }
        }
        marks.add(mark to line)
        if (!busy) {
          line.setOnClickListener {
            val chosen = picks.choices[q]
            if (question.multi) {
              if (!chosen.add(i)) chosen.remove(i)
            } else {
              val was = i in chosen
              chosen.clear()
              if (!was) chosen.add(i)
            }
            marks.forEachIndexed { n, (m, _) -> if (m.on != n in chosen) m.set(n in chosen, true) }
            ready(ask)
          }
        }
        card.below(line, style.px(if (i == 0) 14f else 8f))
      }
      if (question.own) card.below(field(ask, q, picks, busy), style.px(8f))
    }
    val button = stage.button(stage.words["answer"], true) { answer(ask) }
    send = button
    card.below(button, style.px(16f))
    if (busy) {
      button.isEnabled = false
      button.alpha = 0.5f
    } else {
      ready(ask, animate = false)
    }
    return card
  }

  private fun field(ask: Item.Ask, q: Int, picks: Picks, busy: Boolean) = EditText(context).apply {
    dress(style.body)
    setHintTextColor(style.colors.muted)
    hint = stage.words["ownWords"]
    setText(picks.own[q])
    isEnabled = !busy
    background = rounded(style.colors.surface, style.dp(16f))
    setPadding(style.px(16f), style.px(15f), style.px(16f), style.px(15f))
    minHeight = style.px(56f)
    maxLines = 5
    inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_CAP_SENTENCES or
      InputType.TYPE_TEXT_FLAG_MULTI_LINE or InputType.TYPE_TEXT_FLAG_AUTO_CORRECT
    tint(style)
    addTextChangedListener(object : TextWatcher {
      override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
      override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
      override fun afterTextChanged(s: Editable) {
        picks.own[q] = s.toString()
        ready(ask)
      }
    })
  }

  private fun complete(ask: Item.Ask): Boolean {
    val picks = picks(ask)
    return ask.questions.indices.all { picks.choices[it].isNotEmpty() || picks.own[it].isNotBlank() }
  }

  private fun ready(ask: Item.Ask, animate: Boolean = true) {
    val button = send ?: return
    val on = complete(ask)
    button.isEnabled = on
    val alpha = if (on) 1f else 0.38f
    if (animate) button.animate().alpha(alpha).setDuration(150).start() else button.alpha = alpha
  }

  private fun answer(ask: Item.Ask) {
    if (!complete(ask)) return
    confirmed()
    val picks = picks(ask)
    stage.host.answer(
      ask.id,
      ask.questions.mapIndexed { q, question ->
        Answer(
          picks.choices[q].sorted().map { question.options[it].label },
          picks.own[q].trim().ifEmpty { null }
        )
      }
    )
  }

  private fun folded(ask: Item.Ask, answers: List<Answer>): View {
    val card = ground()
    ask.questions.forEachIndexed { q, question ->
      card.below(stage.label(question.text, style.fact), if (q == 0) 0 else style.px(14f))
      val answer = answers.getOrNull(q)
      val said = ((answer?.choices ?: emptyList()) + listOfNotNull(answer?.text)).joinToString(", ")
      card.below(
        LinearLayout(context).apply {
          gravity = Gravity.TOP
          addView(
            stage.label(said, style.medium),
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
          )
          addView(DoneMark(stage, SystemClock.uptimeMillis().takeIf { height > 0 } ?: 0L))
        },
        style.px(3f)
      )
    }
    return card
  }

  private fun closed(ask: Item.Ask): View {
    val card = ground()
    ask.questions.forEachIndexed { q, question ->
      card.below(stage.label(question.text, style.quiet), if (q == 0) 0 else style.px(8f))
    }
    card.below(stage.label(stage.words["closed"], style.factMedium), style.px(4f))
    return card
  }
}

/** Cursor and handles in the accent, where the system lets one say so. */
fun EditText.tint(style: Style) {
  highlightColor = style.colors.accent.faded(0.28f)
  if (android.os.Build.VERSION.SDK_INT >= 29) {
    textCursorDrawable = rounded(style.colors.accent, style.dp(1f)).apply { setSize(style.px(2f), 0) }
    val tint = android.graphics.PorterDuffColorFilter(style.colors.accent, android.graphics.PorterDuff.Mode.SRC_IN)
    textSelectHandle?.mutate()?.let { it.colorFilter = tint; setTextSelectHandle(it) }
    textSelectHandleLeft?.mutate()?.let { it.colorFilter = tint; setTextSelectHandleLeft(it) }
    textSelectHandleRight?.mutate()?.let { it.colorFilter = tint; setTextSelectHandleRight(it) }
  }
}

/** Something proposed: what it says now, what it would say, and what one can do about it. */
@SuppressLint("ViewConstructor")
class ProposalRowView(stage: Stage) : CardRowView(stage) {
  private var row: Row.Card? = null

  override fun bind(row: Row) {
    row as Row.Card
    val old = this.row
    if (old?.card == row.card && old.place == row.place) return
    this.row = row
    val turned = old?.card?.id == row.card.id && old.card.state != row.card.state
    show(row, card(row.card, turned), true)
    content(row)
  }

  private fun content(row: Row.Card) {
    getChildAt(0)?.setOnLongClickListener {
      stage.host.menu(row, it, it.width / 2f, style.dp(40f))
      true
    }
  }

  private fun card(card: Item.Card, turned: Boolean): View {
    val ground = ground()
    val title = stage.label(card.title, style.headings[1])
    ViewCompat.setAccessibilityHeading(title, true)
    if (card.detail != null) ground.below(stage.label(card.detail, style.factMedium))
    ground.below(title, if (card.detail != null) style.px(3f) else 0)
    card.parts.forEachIndexed { i, part ->
      val pair = part is Part.After && card.parts.getOrNull(i - 1) is Part.Before
      ground.below(part(part), style.px(if (pair) 6f else 14f))
    }
    val busy = card.state == Item.Card.State.BUSY
    val done = card.state == Item.Card.State.DONE
    if (card.note != null || busy) {
      ground.below(
        LinearLayout(context).apply {
          gravity = Gravity.CENTER_VERTICAL
          if (busy) {
            addView(
              FigureView(context).also {
                it.set(style, Presence(Presence.State.THINKING, false, 0.5f, null), 18f)
              },
              LinearLayout.LayoutParams(style.px(36f), style.px(36f)).also {
                it.marginStart = -style.px(9f)
              }
            )
          }
          if (done) {
            addView(
              DoneMark(stage, if (turned) SystemClock.uptimeMillis() else 0L),
              LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
                .also { it.marginEnd = style.px(8f) }
            )
          }
          val words = card.note ?: card.actions.firstOrNull { it.main }?.label ?: ""
          addView(
            stage.label(
              words, style.quiet,
              if (card.state == Item.Card.State.FAILED) style.colors.broken else style.colors.muted
            ),
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
          )
          if (turned) ViewCompat.setAccessibilityLiveRegion(this, ViewCompat.ACCESSIBILITY_LIVE_REGION_POLITE)
        },
        style.px(16f)
      )
    }
    if (!busy && !done) {
      card.actions.sortedByDescending { it.main }.forEachIndexed { i, action ->
        val button = stage.button(action.label, action.main) {
          if (action.main) confirmed()
          stage.host.action(card.id, action.id)
        }
        ground.below(button, style.px(if (i == 0) 18f else 8f))
      }
    }
    return ground
  }

  private fun part(part: Part): View = when (part) {
    is Part.Text -> stage.label(part.text, style.body)
    is Part.Before -> stage.column().apply {
      setPadding(style.px(14f), 0, style.px(14f), 0)
      if (part.label != null) below(stage.label(part.label, style.factMedium))
      below(
        stage.label(part.text, style.quiet).apply {
          paintFlags = paintFlags or Paint.STRIKE_THRU_TEXT_FLAG
        }
      )
    }
    is Part.After -> stage.column().apply {
      background = rounded(style.colors.added, style.dp(14f))
      setPadding(style.px(14f), style.px(12f), style.px(14f), style.px(12f))
      if (part.label != null) {
        below(stage.label(part.label, style.factMedium, style.colors.onAdded.faded(0.8f)))
      }
      below(stage.label(part.text, style.body, style.colors.onAdded))
    }
    is Part.Facts -> stage.column().apply {
      part.facts.forEachIndexed { i, (name, value) ->
        // Side by side while there is room; with large text one above the other.
        val stacked = style.scale > 1.35f
        val line = LinearLayout(context).apply {
          orientation = if (stacked) LinearLayout.VERTICAL else LinearLayout.HORIZONTAL
          gravity = Gravity.TOP
          val weight = if (stacked) ViewGroup.LayoutParams.MATCH_PARENT else 0
          addView(
            stage.label(name, style.quiet),
            LinearLayout.LayoutParams(weight, ViewGroup.LayoutParams.WRAP_CONTENT, if (stacked) 0f else 2f)
          )
          addView(
            stage.label(value, style.body).apply { fontFeatureSettings = "tnum" },
            LinearLayout.LayoutParams(weight, ViewGroup.LayoutParams.WRAP_CONTENT, if (stacked) 0f else 3f)
              .also { if (!stacked) it.marginStart = style.px(12f) }
          )
        }
        below(line, if (i == 0) 0 else style.px(if (stacked) 10f else 6f))
      }
    }
    is Part.Link -> LinearLayout(context).apply {
      gravity = Gravity.CENTER_VERTICAL
      minimumHeight = style.px(56f)
      setPadding(style.px(16f), style.px(11f), style.px(14f), style.px(11f))
      background = ripple(style, style.colors.surface, style.dp(16f))
      isClickable = true
      accessibilityDelegate = AsButton
      setOnClickListener { stage.host.link(part.href) }
      addView(
        stage.column().apply {
          below(stage.label(part.title, style.medium))
          if (part.detail != null) below(stage.label(part.detail, style.fact), style.px(1f))
        },
        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
      )
      addView(ChevronView(stage))
    }
  }
}

@SuppressLint("ViewConstructor")
private class ChevronView(private val stage: Stage) : View(stage.context) {
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val size = (stage.style.body.paint.textSize * 1.2f).toInt()
    setMeasuredDimension(size, size)
  }

  override fun onDraw(canvas: Canvas) {
    val s = width * 0.2f
    line(paint, stage.style.colors.muted, stage.style.dp(1.75f))
    canvas.translate(width / 2f, height / 2f)
    if (layoutDirection == LAYOUT_DIRECTION_RTL) canvas.scale(-1f, 1f)
    canvas.drawLine(-s / 2, -s, s / 2, 0f, paint)
    canvas.drawLine(s / 2, 0f, -s / 2, s, paint)
  }
}

/** One sentence in place, with what one can do about it. */
@SuppressLint("ViewConstructor")
class NoticeRowView(stage: Stage) : CardRowView(stage) {
  private var row: Row.Notice? = null

  override fun bind(row: Row) {
    row as Row.Notice
    if (this.row == row) return
    this.row = row
    val notice = row.notice
    val color = if (notice.tone == Tone.PLAIN) style.colors.muted else style.colors.of(notice.tone)
    val column = stage.column()
    column.below(
      LinearLayout(context).apply {
        gravity = Gravity.TOP
        if (notice.tone != Tone.PLAIN) {
          addView(
            View(context).apply { background = rounded(color, style.dp(4f)) },
            LinearLayout.LayoutParams(style.px(8f), style.px(8f)).also {
              it.topMargin = (style.body.lineHeight - style.px(8f)) / 2
              it.marginEnd = style.px(12f)
            }
          )
        }
        addView(
          stage.label(notice.text, if (notice.tone == Tone.PLAIN) style.quiet else style.body),
          LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
      }
    )
    if (notice.action != null) {
      column.addView(
        stage.button(notice.action.label, false) { stage.host.action(notice.id, notice.action.id) },
        LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
          .also {
            it.topMargin = style.px(10f)
            if (notice.tone != Tone.PLAIN) it.marginStart = style.px(20f)
          }
      )
    }
    show(row, column, true)
  }
}
