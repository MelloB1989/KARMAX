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

  /** How much of the way from the old height to the new one is left. */
  protected var left = 0f
    private set

  init {
    clipChildren = true
  }

  /** The content grows or shrinks by itself: go there, do not jump. */
  protected fun grow() {
    if (height > 0 && motionAllowed()) {
      from = height
      since = SystemClock.uptimeMillis()
    }
    requestLayout()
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
    clipChildren = true
    this.content = content
    addView(content)
    requestLayout()
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val view = content ?: return setMeasuredDimension(width, 0)
    view.measure(exactly(width - 2 * stage.side(width)), MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED))
    var height = gap + view.measuredHeight
    left = 0f
    if (since != 0L) {
      val t = ((SystemClock.uptimeMillis() - since) / 380f).coerceIn(0f, 1f)
      if (t < 1f) {
        val k = Spring.getInterpolation(t)
        height = lerp(from.toFloat(), height.toFloat(), k).roundToInt()
        left = 1 - k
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
    // On its way the card ends where the row ends, round corners and all.
    view.layout(side, gap, side + view.measuredWidth, if (left != 0f) maxOf(gap, height) else gap + view.measuredHeight)
  }

  /** The card that was here goes while its place gets smaller. */
  private var ghost = 0L
  private val shade = Paint(Paint.ANTI_ALIAS_FLAG)

  protected fun leave() {
    if (motionAllowed()) ghost = SystemClock.uptimeMillis()
  }

  override fun dispatchDraw(canvas: Canvas) {
    if (ghost != 0L) {
      val t = (SystemClock.uptimeMillis() - ghost) / 300f
      if (t >= 1f) {
        ghost = 0L
      } else {
        val side = stage.side(width).toFloat()
        val r = style.dp(style.theme.card)
        shade.color = style.colors.raised.faded(1 - t)
        canvas.drawRoundRect(side, gap.toFloat(), width - side, height.toFloat(), r, r, shade)
        postInvalidateOnAnimation()
      }
    }
    if (left == 0f) return super.dispatchDraw(canvas)
    // The list cuts nothing, so that light may shine out of a row; what does not fit yet waits here.
    canvas.save()
    canvas.clipRect(0, 0, width, height)
    super.dispatchDraw(canvas)
    canvas.restore()
  }

  /** It has just come, while somebody was looking. */
  open fun enter() = Unit

  protected fun ground(): LinearLayout = stage.column().apply {
    background = rounded(style.colors.raised, style.dp(style.theme.card))
    // Grounds inside reach a little further out than the words.
    clipToPadding = false
    clipChildren = false
    val p = style.px(20f)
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
    if (old?.key != row.key) {
      spots.clear()
      labels = emptyList()
    }
    this.row = row
    journeys = emptyList()
    val ask = row.ask
    keep()
    val content = when {
      ask.answered != null || ask.state == Item.Ask.State.CLOSED -> folded(ask, ask.answered)
      else -> open(ask)
    }
    val over = ask.answered != null && old?.ask?.id == ask.id && old.ask.answered == null
    val places = if (over) ask.questions.indices.map { q -> spot(q, ask.answered?.getOrNull(q)) } else emptyList()
    show(row, content, !over)
    if (over && height > 0 && motionAllowed()) {
      grow()
      leave()
      travel(places)
    }
  }

  /** The labels of the options, per question, and where each stood when it was last on the screen. */
  private var labels: List<Map<String, View>> = emptyList()
  private val spots = HashMap<Pair<Int, String>, IntArray>()

  private fun keep() {
    labels.forEachIndexed { q, all ->
      for ((label, view) in all) place(view)?.let { spots[q to label] = it }
    }
  }

  /** Where the answer comes from, whoever has given it: here, or on another device. */
  private fun spot(q: Int, answer: Answer?): IntArray? =
    answer?.choices?.firstNotNullOfOrNull { spots[q to it] } ?: answer?.text?.let { spots[q to OWN] }

  private var said: List<View> = emptyList()
  private var heads: List<View> = emptyList()
  private var lines: List<View> = emptyList()

  private fun place(view: View): IntArray? {
    if (view.width == 0) return null
    val spot = android.graphics.Rect(0, 0, view.width, view.height)
    return runCatching { offsetDescendantRectToMyCoords(view, spot) }.map {
      intArrayOf(spot.left + view.paddingLeft, spot.top + view.paddingTop)
    }.getOrNull()
  }

  /** The chosen words go themselves from their row to the line that stays. */
  private fun travel(places: List<IntArray?>) {
    val words = said
    // The question comes when the card has made room for it.
    for (head in heads) {
      head.alpha = 0f
      head.animate().alpha(1f).setStartDelay(180).setDuration(220).start()
    }
    journeys = words.mapIndexedNotNull { q, view -> places.getOrNull(q)?.let { Journey(view, it) } }
    // Nobody cuts them on their way, not even the row: what is new is much smaller than the
    // card was, and the words begin far below it.
    for (journey in journeys) {
      var parent = journey.view.parent
      while (parent is ViewGroup) {
        parent.clipChildren = false
        if (parent === this) break
        parent = parent.parent
      }
    }
  }

  private class Journey(val view: View, val from: IntArray)

  private var journeys: List<Journey> = emptyList()

  /** The words move with the edge of the card that closes, so they never fall out of it. */
  override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
    super.onLayout(changed, l, t, r, b)
    if (journeys.isEmpty()) return
    for ((view, from) in journeys.map { it.view to it.from }) {
      view.translationX = 0f
      view.translationY = 0f
      val to = place(view) ?: continue
      view.translationX = (from[0] - to[0]) * left
      view.translationY = (from[1] - to[1]) * left
    }
    if (left == 0f) journeys = emptyList()
  }

  override fun enter() {
    lines.forEachIndexed { i, line ->
      line.alpha = 0f
      line.translationY = style.dp(12f)
      line.animate().alpha(1f).translationY(0f).setStartDelay(120L + 40 * i).setDuration(340)
        .setInterpolator(Spring).start()
    }
  }

  private fun picks(ask: Item.Ask) = stage.picks.getOrPut(ask.id) { Picks(ask.questions.size) }

  private fun open(ask: Item.Ask): View {
    val card = ground()
    val picks = picks(ask)
    val busy = ask.state == Item.Ask.State.BUSY
    val names = List(ask.questions.size) { HashMap<String, View>() }
    labels = names
    val rows = ArrayList<View>()
    ask.questions.forEachIndexed { q, question ->
      if (question.header != null) {
        card.below(stage.label(question.header, style.fact), if (q == 0) 0 else style.px(24f))
      }
      val title = stage.label(question.text, style.headings[2])
      ViewCompat.setAccessibilityHeading(title, true)
      card.below(title, style.px(if (question.header != null) 4f else if (q == 0) 0f else 24f))
      val marks = ArrayList<Choice>()
      var own: EditText? = null
      question.options.forEachIndexed { i, option ->
        val mark = MarkView(stage, question.multi)
        val name = stage.label(option.label, style.medium)
        val about = option.about?.let { stage.label(it, style.fact) }
        val line = FillLine(stage, style.dp(style.theme.card - 8f)).apply {
          gravity = Gravity.CENTER_VERTICAL
          minimumHeight = style.px(52f)
          setPadding(style.px(14f), style.px(10f), style.px(14f), style.px(10f))
          isClickable = !busy
          addView(
            mark,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
              .also { it.marginEnd = style.px(14f) }
          )
          addView(
            stage.column().apply {
              below(name)
              if (about != null) below(about)
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
          )
          contentDescription = listOfNotNull(option.label, option.about).joinToString(". ")
        }
        val choice = Choice(mark, line, name, about)
        choice.set(i in picks.choices[q], false)
        names[q][option.label] = name
        rows.add(line)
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
        marks.add(choice)
        if (!busy) {
          line.setOnClickListener {
            val chosen = picks.choices[q]
            if (question.multi) {
              if (!chosen.add(i)) chosen.remove(i)
            } else {
              val was = i in chosen
              chosen.clear()
              if (!was) chosen.add(i)
              if (!was) own?.text?.clear()
            }
            marks.forEachIndexed { n, choice -> choice.set(n in chosen, true) }
            ready(ask)
          }
        }
        card.wide(line, style.px(if (i == 0) 10f else 6f))
      }
      if (question.own) {
        own = field(ask, q, picks, busy) {
          if (!question.multi) marks.forEach { it.set(false, true) }
        }
        card.wide(own, style.px(6f))
        rows.add(own)
        names[q][OWN] = own
      }
    }
    val button = stage.button(stage.words["answer"], true) { answer(ask) }
    send = button
    lines = rows
    card.wide(button, style.px(16f))
    if (busy) {
      button.isEnabled = false
      button.alpha = 0.5f
    } else {
      ready(ask, animate = false)
    }
    return card
  }

  /** One of the rows; the chosen one stands on a ground of its own. */
  private inner class Choice(
    val mark: MarkView, val line: FillLine, val name: android.widget.TextView, val about: android.widget.TextView?
  ) {
    fun set(on: Boolean, animate: Boolean) {
      if (animate && mark.on == on) return
      mark.set(on, animate)
      val ink = if (on) style.colors.onAdded else style.colors.text
      line.foreground = ripple(style, 0, style.dp(style.theme.card - 8f), ink)
      line.set(on, animate)
      name.setTextColor(ink)
      about?.setTextColor(if (on) style.colors.onAdded.faded(0.8f) else style.colors.muted)
    }
  }

  /** The options reach a little further out than the words of the card. */
  private fun LinearLayout.wide(view: View, gap: Int) {
    below(view, gap)
    (view.layoutParams as LinearLayout.LayoutParams).let {
      it.marginStart = -style.px(8f)
      it.marginEnd = -style.px(8f)
    }
  }

  private fun field(ask: Item.Ask, q: Int, picks: Picks, busy: Boolean, typed: () -> Unit) = EditText(context).apply {
    dress(style.field)
    setHintTextColor(style.colors.muted)
    hint = stage.words["ownWords"]
    setText(picks.own[q])
    isEnabled = !busy
    background = rounded(style.colors.surface, style.dp(style.theme.card - 8f))
    setPadding(style.px(14f), style.px(13f), style.px(14f), style.px(13f))
    minHeight = style.target
    maxLines = 5
    inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_CAP_SENTENCES or
      InputType.TYPE_TEXT_FLAG_MULTI_LINE or InputType.TYPE_TEXT_FLAG_AUTO_CORRECT
    tint(style)
    addTextChangedListener(object : TextWatcher {
      override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
      override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
      override fun afterTextChanged(s: Editable) {
        picks.own[q] = s.toString()
        if (s.isNotBlank() && !ask.questions[q].multi && picks.choices[q].isNotEmpty()) {
          picks.choices[q].clear()
          typed()
        }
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
    if (on == (button.visibility == VISIBLE)) return
    button.visibility = if (on) VISIBLE else GONE
    if (on && animate && motionAllowed()) {
      button.alpha = 0f
      button.animate().alpha(1f).setDuration(260).start()
    } else {
      button.alpha = 1f
    }
    if (animate) grow()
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

  /** What is over needs no card any more: the question small, the choice, a mark. */
  private fun folded(ask: Item.Ask, answers: List<Answer>?): View {
    val column = stage.column()
    val words = ArrayList<View>()
    said = words
    val asked = ArrayList<View>()
    heads = asked
    ask.questions.forEachIndexed { q, question ->
      val answer = answers?.getOrNull(q)
      val said = ((answer?.choices ?: emptyList()) + listOfNotNull(answer?.text)).joinToString(", ")
      column.below(
        LinearLayout(context).apply {
          gravity = Gravity.TOP
          if (answers != null) {
            addView(
              DoneMark(stage, if (this@AskRowView.height > 0) SystemClock.uptimeMillis() else 0L),
              LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
                .also { it.marginEnd = style.px(10f) }
            )
          }
          addView(
            stage.column().apply {
              below(stage.label(question.text, style.fact).also(asked::add))
              below(
                if (answers != null) stage.label(said, style.medium).also(words::add) else stage.label(stage.words["closed"], style.fact)
              )
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
          )
        },
        if (q == 0) 0 else style.px(8f)
      )
    }
    return column
  }

  private companion object {
    /** Where the field for own words stands among the labels; no option is called that. */
    const val OWN = ""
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
    buttons = if (turned && row.card.state == Item.Card.State.DONE) actions?.places(old.card.actions) else null
    val fresh = if (isAttachedToWindow && row.key == arrived) born else 0L
    show(row, card(row.card, turned, fresh), !turned || row.card.state != Item.Card.State.DONE)
    if (turned && row.card.state == Item.Card.State.DONE) grow()
    content(row)
  }

  private var actions: ActionsView? = null

  /** Its buttons, while it has any. */
  val foot: View? get() = actions?.takeIf { it.isAttachedToWindow && it.height > 0 }
  private var buttons: List<ButtonPlace>? = null

  private var arrived: String? = null
  private var born = 0L

  /** What is proposed is shown as it would happen: the old goes, the new comes. */
  override fun enter() {
    val row = row ?: return
    if (!motionAllowed()) return
    arrived = row.key
    born = SystemClock.uptimeMillis()
    show(row, card(row.card, false, born), false)
    content(row)
  }

  private fun content(row: Row.Card) {
    getChildAt(0)?.setOnLongClickListener {
      stage.host.menu(row, it, it.width / 2f, style.dp(40f))
      true
    }
  }

  private fun card(card: Item.Card, turned: Boolean, fresh: Long): View {
    val ground = ground()
    val title = stage.label(card.title, style.headings[2])
    ViewCompat.setAccessibilityHeading(title, true)
    ground.below(title)
    if (card.detail != null) ground.below(stage.label(card.detail, style.fact), style.px(2f))
    card.parts.forEachIndexed { i, part ->
      val pair = part is Part.After && card.parts.getOrNull(i - 1) is Part.Before
      ground.below(part(part, fresh), style.px(if (pair) 10f else 16f))
      if (part is Part.After) {
        (ground.getChildAt(ground.childCount - 1).layoutParams as LinearLayout.LayoutParams).let {
          it.marginStart = -style.px(4f)
          it.marginEnd = -style.px(4f)
        }
      }
    }
    val busy = card.state == Item.Card.State.BUSY
    val done = card.state == Item.Card.State.DONE
    if (done) {
      ground.below(DoneLine(stage, card.note ?: "", if (turned) SystemClock.uptimeMillis() else 0L, buttons), style.px(18f))
      (ground.getChildAt(ground.childCount - 1).layoutParams as LinearLayout.LayoutParams).bottomMargin = -style.px(6f)
    } else if (card.note != null) {
      ground.below(
        LinearLayout(context).apply {
          gravity = Gravity.CENTER_VERTICAL
          if (card.state == Item.Card.State.FAILED) {
            addView(
              AlertMark(stage),
              LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
                .also { it.marginEnd = style.px(8f) }
            )
          }
          addView(
            stage.label(
              card.note, style.quiet,
              if (card.state == Item.Card.State.FAILED) style.colors.broken else style.colors.muted
            ),
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
          )
          if (turned) ViewCompat.setAccessibilityLiveRegion(this, ViewCompat.ACCESSIBILITY_LIVE_REGION_POLITE)
        },
        style.px(16f)
      )
    }
    if (!done) {
      if (card.actions.isNotEmpty()) {
        val actions = ActionsView(stage)
        this.actions = actions
        for (action in card.actions) {
          actions.addView(
            stage.button(action.label, action.main) {
              if (action.main) confirmed()
              stage.host.action(card.id, action.id)
            }.apply {
              isEnabled = !busy
              if (busy) alpha = 0.6f
            }
          )
        }
        ground.below(actions, style.px(18f))
        (actions.layoutParams as LinearLayout.LayoutParams).let {
          it.marginStart = -style.px(6f)
          it.marginEnd = -style.px(6f)
          it.bottomMargin = -style.px(6f)
        }
      }
    }
    return ground
  }

  private fun part(part: Part, fresh: Long): View = when (part) {
    is Part.Text -> stage.label(part.text, style.body)
    is Part.Before -> stage.column().apply {
      if (part.label != null) below(stage.label(part.label, style.fact))
      val old = StruckText(stage, part.text, fresh)
      if (part.label == null) old.contentDescription = stage.words.said("before", part.text)
      below(old)
    }
    is Part.After -> Uncovered(stage, fresh).apply {
      background = rounded(style.colors.added, style.dp(14f))
      setPadding(style.px(14f), style.px(12f), style.px(14f), style.px(12f))
      if (part.label != null) {
        below(stage.label(part.label, style.fact, style.colors.onAdded.faded(0.8f)))
      }
      val new = stage.label(part.text, style.card, style.colors.onAdded)
      if (part.label == null) new.contentDescription = stage.words.said("after", part.text)
      below(new)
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

/** Side by side, together as wide as the card; one below the other when the words are long. */
@SuppressLint("ViewConstructor")
private class ActionsView(stage: Stage) : ViewGroup(stage.context) {
  private val gap = stage.style.px(6f)
  private var stacked = false

  /** Where its buttons stand, seen from the words of the card. */
  fun places(actions: List<Action>): List<ButtonPlace>? {
    if (width == 0 || actions.size != childCount) return null
    return actions.mapIndexed { i, action ->
      val view = getChildAt(i)
      ButtonPlace(
        android.graphics.RectF(view.left - gap.toFloat(), view.top.toFloat(), view.right - gap.toFloat(), view.bottom.toFloat()),
        action.label, action.main
      )
    }
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val free = MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
    val views = (0 until childCount).map(::getChildAt)
    views.forEach { it.measure(free, free) }
    val natural = views.sumOf { it.measuredWidth } + gap * (childCount - 1)
    stacked = natural > width
    if (stacked) {
      views.forEach { it.measure(exactly(width), free) }
      return setMeasuredDimension(width, views.sumOf { it.measuredHeight } + gap * (childCount - 1))
    }
    val more = (width - natural) / childCount
    views.forEach { it.measure(exactly(it.measuredWidth + more), free) }
    val tall = views.maxOf { it.measuredHeight }
    views.forEach { it.measure(exactly(it.measuredWidth), exactly(tall)) }
    setMeasuredDimension(width, tall)
  }

  override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
    var at = 0
    val back = layoutDirection == LAYOUT_DIRECTION_RTL
    for (i in 0 until childCount) {
      val view = getChildAt(i)
      if (stacked) {
        view.layout(0, at, view.measuredWidth, at + view.measuredHeight)
        at += view.measuredHeight + gap
      } else {
        val x = if (back) width - at - view.measuredWidth else at
        view.layout(x, 0, x + view.measuredWidth, view.measuredHeight)
        at += view.measuredWidth + gap
      }
    }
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
    val color = style.colors.of(notice.tone)
    val inset = style.px(18f)
    val column = stage.column()
    column.below(
      LinearLayout(context).apply {
        gravity = Gravity.TOP
        if (notice.tone != Tone.PLAIN) {
          addView(
            View(context).apply { background = rounded(color, style.dp(4f)) },
            LinearLayout.LayoutParams(style.px(8f), style.px(8f)).also {
              it.topMargin = (style.card.lineHeight - style.px(8f)) / 2
              it.marginEnd = inset - style.px(8f)
            }
          )
        }
        addView(
          stage.label(notice.text, style.card, style.colors.muted),
          LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
      }
    )
    if (notice.action != null) {
      column.addView(
        stage.label(notice.action.label, style.medium).apply {
          gravity = Gravity.CENTER_VERTICAL
          minHeight = style.target
          setPadding(style.px(10f), 0, style.px(10f), 0)
          background = ripple(style, 0, style.dp(12f))
          accessibilityDelegate = AsButton
          setOnClickListener { stage.host.action(notice.id, notice.action.id) }
        },
        LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
          .also { it.marginStart = (if (notice.tone != Tone.PLAIN) inset else 0) - style.px(10f) }
      )
    }
    show(row, column, true)
  }
}
