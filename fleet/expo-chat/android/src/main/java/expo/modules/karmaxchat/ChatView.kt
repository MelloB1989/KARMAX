package expo.modules.karmaxchat

import android.animation.ValueAnimator
import android.annotation.SuppressLint
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.res.Configuration
import android.graphics.Canvas
import android.graphics.LinearGradient
import android.graphics.Paint
import android.graphics.Rect
import android.graphics.RectF
import android.graphics.Shader
import android.graphics.Typeface
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.view.GestureDetector
import android.view.HapticFeedbackConstants
import android.view.MotionEvent
import android.view.View
import android.view.ViewGroup
import android.view.ViewTreeObserver
import android.view.animation.PathInterpolator
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsAnimationCompat
import androidx.core.view.WindowInsetsCompat
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import java.util.UUID
import java.util.concurrent.Executors
import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.exp
import kotlin.math.max
import kotlin.math.roundToInt

data class Starter(val text: String, val send: String?)

data class Insets(val top: Float, val bottom: Float)

/** Everything that comes as props, read and ready. */
data class Setup(
  val theme: Theme,
  val words: Words,
  val composer: Composer,
  val presence: Presence,
  val greeting: String?,
  val starters: List<Starter>,
  val hasOlder: Boolean,
  val insets: Insets
)

/**
 * The whole chat. It knows nothing of React: rows and patches come in as text, what the
 * reader does goes out through `out`.
 */
@SuppressLint("ViewConstructor")
class ChatView(
  context: Context,
  private val out: Out,
  private val font: (String) -> Typeface? = { null }
) : ViewGroup(context), Host, ComposerView.Events {
  interface Out {
    fun send(id: String, text: String, files: List<String>)
    fun stop()
    fun attach(id: String?)
    fun paste(files: List<Map<String, String>>)

    /** A tap on a file, in the message `item` or at the field. */
    fun file(file: String, item: String?)
    fun fileRemove(file: String)
    fun fileRetry(file: String)

    /** These pictures come into sight and are not on the device yet. */
    fun missing(files: List<String>)
    fun choice(id: String, value: String)
    fun answer(question: String, answers: List<Answer>)
    fun action(item: String, action: String)
    fun link(url: String)
    fun draft(text: String)
    fun older()
    fun retry(id: String)
  }

  private val main = Handler(Looper.getMainLooper())

  /** The app's picture of the moon is there, or is not waited for any more: all moons are drawn again, and nothing changes its place. */
  private val surfaced = { if (setup?.theme?.moon != null) again(this) }

  private fun again(view: View) {
    view.invalidate()
    if (view is ViewGroup) for (i in 0 until view.childCount) again(view.getChildAt(i))
  }
  private var setup: Setup? = null
  private var stage: Stage? = null
  private var flat: Flattener? = null
  private var adapter: ChatAdapter? = null
  private var composer: ComposerView? = null
  private var empty: EmptyView? = null
  private var below: BelowButton? = null
  private val list = Page(context)
  private val lines = LinearLayoutManager(context)

  // ---------------------------------------------------------------- what is shown

  private class Entry(val json: String, val item: Item, var rows: List<Row>) {
    var gap = -1
  }

  /** An answer that is being written, or was a moment ago. */
  private class Stream(var blocks: List<Block>, var done: Boolean) {
    val reveal = Reveal()
    var rows: List<Row> = emptyList()
    var cut: List<Row> = emptyList()
    var gap = 0
    var began = false
    var greeted = false

    /** There is text that has not been drawn yet. */
    val busy get() = began && reveal.position < rows.sumOf { it.size }
  }

  private var order: List<String> = emptyList()
  private val entries = HashMap<String, Entry>()
  private val streams = HashMap<String, Stream>()
  private val local = LinkedHashMap<String, Item.Mine>()
  private val late = HashSet<String>()
  private var opened = false
  private var eager = 0L
  private val arriving = HashSet<String>()
  private val folding = HashSet<String>()

  init {
    clipChildren = false
    list.layoutManager = lines
    list.itemAnimator = null
    list.clipToPadding = false
    // The light of the figure reaches beyond its row.
    list.clipChildren = false
    list.setHasFixedSize(true)
    list.isVerticalScrollBarEnabled = false
    list.setItemViewCacheSize(6)
    list.recycledViewPool.setMaxRecycledViews(0, 24)
    list.addOnScrollListener(object : RecyclerView.OnScrollListener() {
      override fun onScrollStateChanged(view: RecyclerView, state: Int) {
        if (state == RecyclerView.SCROLL_STATE_DRAGGING) pinned = false
        if (state == RecyclerView.SCROLL_STATE_IDLE) {
          if (distance() < near) pinned = true
          wake()
        }
      }

      override fun onScrolled(view: RecyclerView, dx: Int, dy: Int) {
        // Not in here: the list may not get other rows while it moves.
        if (view.scrollState == RecyclerView.SCROLL_STATE_DRAGGING && dy < 0 && writing) view.post(::hurry)
        if (view.scrollState != RecyclerView.SCROLL_STATE_IDLE && dy > 0 && distance() < near / 6) pinned = true
        older()
        showBelow()
      }
    })
    val taps = GestureDetector(context, object : GestureDetector.SimpleOnGestureListener() {
      override fun onSingleTapUp(e: MotionEvent): Boolean {
        hurry()
        return false
      }
    })
    // It only listens: a link or a button under the finger gets its tap as well.
    list.addOnItemTouchListener(object : RecyclerView.SimpleOnItemTouchListener() {
      override fun onInterceptTouchEvent(view: RecyclerView, e: MotionEvent): Boolean {
        taps.onTouchEvent(e)
        return false
      }
    })
    addView(list)
    ViewCompat.setWindowInsetsAnimationCallback(this, Keyboard())
  }

  private val near get() = (stage?.style?.px(56f) ?: 100)

  /** Not shown before the look is known. */
  fun set(next: Setup) {
    val old = setup
    setup = next
    if (stage == null || old?.theme != next.theme || old.words != next.words) dress()
    if (old?.presence != next.presence && next.presence.state != Presence.State.IDLE) eager = 0L
    if (old?.composer != next.composer) composer?.set(next.composer)
    if (old?.greeting != next.greeting || old?.starters != next.starters) empty?.set(next.greeting, next.starters)
    if (old?.insets != next.insets) requestLayout()
    if (old?.hasOlder != next.hasOlder) asked = false
    presence()
  }

  override fun onConfigurationChanged(newConfig: Configuration?) {
    super.onConfigurationChanged(newConfig)
    val style = stage?.style ?: return
    val now = Style(context, style.theme, font)
    if (now.dark != style.dark || now.scale != style.scale || now.dp(1f) != style.dp(1f)) dress()
  }

  /** A new look: every row is laid out again, but nobody loses their place. */
  private fun dress() {
    val setup = setup ?: return
    val old = stage
    val style = Style(context, setup.theme, font)
    setup.theme.moon?.let { MoonSurface.read(context, it, style.dp(EmptyView.FIGURE).roundToInt()) }
    val stage = Stage(context, style, setup.words, this)
    if (old != null) {
      stage.takeOver(old)
      old.menu?.dismiss()
      flight = null
    }
    this.stage = stage
    val flat = Flattener(style).also { this.flat = it }
    for (entry in entries.values) {
      entry.rows = flat.rows(entry.item, entry.item.id in late)
      entry.gap = -1
    }
    for ((id, stream) in streams) {
      stream.rows = flat.answer(id, stream.blocks, !stream.done)
      stream.cut = stream.reveal.cut(stream.rows)
      stream.gap = -1
    }
    val place = lines.onSaveInstanceState()
    adapter = ChatAdapter(stage, ::bound).also { list.adapter = it }
    if (old != null) lines.onRestoreInstanceState(place)

    val before = composer
    composer = ComposerView(stage, this).also {
      if (before != null) it.take(before) else it.set(setup.composer)
    }
    empty?.let(::removeView)
    empty = EmptyView(stage) { starter -> send(starter.send ?: starter.text, emptyList(), null) }.also {
      it.set(setup.greeting, setup.starters)
      it.visibility = GONE
      addView(it)
    }
    val stood = old != null && greeting
    greeting = false
    below?.let(::removeView)
    leap?.cancel()
    off = 0f
    below = BelowButton(stage) { scrollToEnd(true) }.also { addView(it) }
    addView(composer)
    // The new field first has the focus, then the old one goes: so the keyboard stays.
    if (before != null) {
      composer?.takeFocus(before)
      removeView(before)
    }
    fadeKey = 0
    composer?.writing = writing
    show()
    if (stood) empty?.settle()
    showBelow()
  }

  fun rows(next: List<List<String>>) {
    val flat = flat
    val ids = ArrayList<String>(next.size)
    val seen = HashSet<String>(next.size)
    // What stands above something known is history that was loaded, not news.
    val news = next.indexOfLast { it.getOrNull(0).let { id -> id in entries || id in local } }
    for ((at, row) in next.withIndex()) {
      val id = row.getOrNull(0) ?: continue
      val json = row.getOrNull(1) ?: continue
      if (!seen.add(id)) continue
      val old = entries[id]
      if (old != null && old.json == json) {
        ids.add(id)
        continue
      }
      val item = runCatching { Reader.item(json) }.getOrNull() ?: continue
      ids.add(id)
      val new = opened && old == null && id !in local && at > news
      if (new) arriving.add(id)
      if (item is Item.Reply) follow(item, new)
      if (item is Item.Work && item.seconds != null && (old?.item as? Item.Work)?.seconds == null && old != null) {
        folding.add(id)
      }
      if (item is Item.Mine) {
        if (item.state == Item.Mine.State.SENDING) lateSoon(id) else late.remove(id)
        if (item.state == Item.Mine.State.FAILED) eager = 0L
      }
      entries[id] = Entry(json, item, flat?.rows(item, id in late) ?: emptyList())
    }
    for (id in seen) local.remove(id)
    entries.keys.retainAll(seen)
    // A patch may be here before its row: keep a few, not everything ever sent.
    if (streams.size > 8) streams.keys.retainAll { it in seen || !streams.getValue(it).done }
    if (ids != order) asked = false
    order = ids
    show()
    if (!opened && ids.isNotEmpty()) {
      opened = true
      pinned = true
      jump = true
    }
    wake()
  }

  /** What a row says about an answer: all of it when it is done, else only the first time. */
  private fun follow(item: Item.Reply, new: Boolean) {
    val stream = streams[item.id]
    if (stream == null) {
      if (item.done && !new) return
      streams[item.id] = Stream(item.blocks, item.done).also {
        // What was there when the chat was opened was read long ago.
        it.rows = flat?.answer(item.id, item.blocks, !item.done) ?: emptyList()
        if (!new) it.reveal.all(it.rows)
        // Whole at once, or its first text faster than its row: somebody is looking, it is written.
        it.began = item.done || (new && item.blocks.isNotEmpty())
        it.cut = it.reveal.cut(it.rows)
      }
      return
    }
    if (item.done && (!stream.done || stream.blocks != item.blocks)) {
      stream.blocks = item.blocks
      stream.done = true
      stream.rows = flat?.answer(item.id, item.blocks, false)?.spaced(stream.gap) ?: emptyList()
      stream.began = true
    }
  }

  fun patch(id: String, from: Int, blocks: List<Block>, done: Boolean) {
    val stream = streams.getOrPut(id) {
      val known = entries[id]?.item as? Item.Reply
      Stream(known?.blocks ?: emptyList(), false).also {
        it.rows = flat?.answer(id, it.blocks, true) ?: emptyList()
        if (known?.done == true) it.reveal.all(it.rows)
      }
    }
    stream.blocks = stream.blocks.take(from) + blocks
    stream.done = done
    stream.rows = flat?.answer(id, stream.blocks, !done)?.spaced(stream.gap) ?: emptyList()
    stream.began = true
    wake()
  }

  private var greeting = false

  /** Where the large figure of the empty chat stood, for the moment in which the small one appears. */
  private var landing: FloatArray? = null

  /** The rows of the list, from what is known now. */
  private fun show() {
    val stage = stage ?: return
    val adapter = adapter ?: return
    val flat = flat ?: return
    val all = ArrayList<Row>(adapter.itemCount + 8)
    var last: Item? = null
    var held = false
    for (id in order) {
      val entry = entries[id] ?: continue
      // What follows an answer waits until the answer has been written.
      if (held && entry.item !is Item.Mine) continue
      val gap = flat.gap(last, entry.item)
      last = entry.item
      val stream = streams[id]
      if (stream != null) {
        if (stream.busy) held = true
        if (stream.gap != gap) {
          stream.gap = gap
          stream.rows = stream.rows.spaced(gap)
          stream.cut = stream.cut.spaced(gap)
        }
        all.addAll(stream.cut)
      } else {
        if (entry.gap != gap) {
          entry.gap = gap
          entry.rows = entry.rows.spaced(gap)
        }
        all.addAll(entry.rows)
      }
    }
    for (mine in local.values) {
      val gap = flat.gap(last, mine)
      last = mine
      all.addAll(flat.rows(mine, mine.id in late).spaced(gap))
    }
    if (all.isNotEmpty()) {
      val work = (last as? Item.Work)?.takeIf { it.seconds == null }
      if (work != null) all.removeAt(all.size - 1)
      all.add(Row.Figure(Place(stage.style.itemGap), work))
    }
    adapter.submit(all, list)
    val nothing = all.isEmpty() && setup?.greeting != null
    empty?.let {
      if (nothing != greeting) {
        greeting = nothing
        if (nothing) {
          it.appear()
        } else {
          if (motionAllowed() && it.width > 0) {
            val from = it.figureAt()
            landing = from
            main.post { landing = null }
          }
          it.leave()
        }
        requestLayout()
      }
    }
    if (width > 0) stage.prepare(all.filter { it !is Row.Figure }, width, layouts)
  }

  private fun List<Row>.spaced(gap: Int): List<Row> =
    if (isEmpty() || first().place.gap == gap) this else listOf(first().spaced(gap)) + drop(1)

  /** Every time a view gets its row. */
  private fun bound(view: View, row: Row) {
    if (view is FigureRowView) {
      view.set(now())
      landing?.let { view.from(it[0], it[1], it[2]) }
      landing = null
    }
    if (view is MineRowView) view.hidden = flight?.id == row.key
    val style = stage!!.style
    val fold = row is Row.Work && folding.remove(row.item)
    if (fold) {
      arriving.remove(row.item)
      enter(view, style.dp(40f), style.dp(12f), 1f, 420)
    } else if (row.item in arriving && row !is Row.Mine) {
      // Text that is being written comes word by word and not as a block.
      if (streams[row.item]?.began != true) {
        if (view is CardRowView && row !is Row.Notice) {
          enter(view, 0f, style.dp(28f), 0.97f, 420)
          if (motionAllowed()) main.post { view.enter() }
        } else {
          enter(view, 0f, style.dp(10f), 1f, 340)
        }
      }
      main.post { arriving.remove(row.item) }
    } else if (view.tag != row.key) {
      view.animate().cancel()
      view.alpha = 1f
      view.translationX = 0f
      view.translationY = 0f
      view.scaleX = 1f
      view.scaleY = 1f
    }
    view.tag = row.key
  }

  private fun enter(view: View, x: Float, y: Float, scale: Float, time: Long) {
    val moves = motionAllowed()
    view.alpha = 0f
    if (moves) {
      view.translationX = x
      view.translationY = y
      view.scaleX = scale
      view.scaleY = scale
    }
    view.animate().alpha(1f).translationX(0f).translationY(0f).scaleX(1f).scaleY(1f)
      .setDuration(time).setInterpolator(if (moves) Spring else EASE).start()
  }

  // ---------------------------------------------------------------- the figure

  /** The figure begins to think at once, before a server has said anything. */
  private fun now(): Presence {
    val presence = setup?.presence ?: Presence(Presence.State.IDLE, false, 0f, null)
    val quiet = presence.state == Presence.State.IDLE || presence.state == Presence.State.THINKING
    if (writing && quiet) return presence.copy(state = Presence.State.WRITING, label = null)
    if (eager == 0L || presence.state != Presence.State.IDLE) return presence
    return presence.copy(state = Presence.State.THINKING, label = null)
  }

  private fun figure(): FigureRowView? {
    for (i in list.childCount - 1 downTo 0) (list.getChildAt(i) as? FigureRowView)?.let { return it }
    return null
  }

  private fun presence() {
    val now = now()
    figure()?.set(now)
    empty?.presence(now)
  }

  // ---------------------------------------------------------------- frame by frame

  private var awake = false
  private var last = 0L

  private val frame = Runnable {
    awake = false
    val now = SystemClock.uptimeMillis()
    val dt = if (last == 0L) 0.016f else ((now - last) / 1000f).coerceIn(0.001f, 0.1f)
    last = now
    var more = stream(now, dt)
    more = slide(now, dt) || more
    more = follow(dt) || more
    if (lag > 0f) {
      lag *= exp(-dt * 14f)
      if (lag < 0.5f) lag = 0f
      more = true
    }
    glide()
    // Drawing ends it; when nobody draws, because the page is hidden, time does.
    flight?.let { if (now - it.began > FLIGHT * OVER + 200) land() else more = true }
    if (more) wake() else last = 0L
  }

  private fun wake() {
    if (awake || !isAttachedToWindow) return
    awake = true
    postOnAnimation(frame)
  }

  private fun stream(now: Long, dt: Float): Boolean {
    var more = false
    var changed = false
    for ((id, stream) in streams) {
      if (id !in entries) continue
      if (!stream.began) continue
      val still = !motionAllowed()
      val before = stream.reveal.position
      val moved = if (still) {
        stream.reveal.all(stream.rows)
        stream.reveal.position != before
      } else {
        stream.reveal.advance(stream.rows, dt, stream.done)
      }
      val total = stream.rows.sumOf { it.size }
      if (moved) {
        if (!stream.greeted) {
          stream.greeted = true
          performHapticFeedback(HapticFeedbackConstants.CLOCK_TICK)
        }
        figure()?.figure?.motion?.kick()
        if (!pinned) fresh = true
      }
      if (moved || stream.reveal.position >= total) {
        val old = stream.cut
        val cut = stream.reveal.cut(stream.rows)
        if (cut != old) {
          // Without movement too: all of it is there at once, and only its colour comes.
          for (i in cut.indices) if (old.getOrNull(i)?.let { it == cut[i] } != true) cut[i].fade = now
          stream.cut = cut
          changed = true
        }
      }
      if (stream.reveal.position < total) {
        more = true
      } else if (stream.done) {
        stream.began = false
        changed = true
        announce(id)
      }
    }
    if (changed) {
      show()
      showBelow()
    }
    writing(more)
    return more
  }

  private var writing = false

  /** Until the last word is drawn the figure writes and the button is Stop. */
  private fun writing(now: Boolean) {
    if (writing == now) return
    writing = now
    composer?.writing = now
    presence()
  }

  @Suppress("DEPRECATION")
  private fun announce(id: String) {
    val text = (entries[id]?.item as? Item.Reply)?.plain ?: return
    val heard = context.getSystemService(android.view.accessibility.AccessibilityManager::class.java)
    if (heard?.isTouchExplorationEnabled == true) announceForAccessibility(text)
  }

  // ---------------------------------------------------------------- staying at the end

  private var pinned = true
  private var jump = false
  private var fresh = false
  private var asked = false

  /** From the end of the text to where it should stand; below 0 there is room left. */
  private fun distance(): Int {
    val count = adapter?.itemCount ?: 0
    if (count == 0) return 0
    val view = lines.findViewByPosition(count - 1) ?: return Int.MAX_VALUE
    return view.bottom - (list.height - list.paddingBottom)
  }

  /**
   * The same, when what is new at the end is not laid out yet: a guess that is large enough
   * to go on, so that a card is travelled to and not jumped to.
   */
  private fun way(): Int {
    val far = distance()
    if (far != Int.MAX_VALUE) return far
    val last = lines.findLastVisibleItemPosition()
    val view = lines.findViewByPosition(last) ?: return far
    if ((adapter?.itemCount ?: 0) - 1 - last > NEAR_ROWS) return far
    return view.bottom - (list.height - list.paddingBottom) + (stage?.style?.px(160f) ?: 0)
  }

  private var hurried = false
  private var lag = 0f
  private var stood = Int.MIN_VALUE

  /**
   * The figure does not fall by a line when the text gets one: for a moment it stays where it
   * is, in the space above it, and glides after while the page moves up.
   */
  private fun glide() {
    val view = figure()
    if (view == null) {
      stood = Int.MIN_VALUE
      lag = 0f
      return
    }
    val y = view.top
    if (writing && motionAllowed() && stood != Int.MIN_VALUE && y > stood) {
      lag = (lag + y - stood).coerceAtMost(stage?.style?.itemGap?.toFloat() ?: 0f)
      wake()
    }
    stood = y
    // A whole block at once is more than that: still it never goes down into the field.
    val sunk = if (writing && pinned && motionAllowed()) way().coerceAtMost(height / 3) - (stage?.style?.itemGap ?: 0) / 2f else 0f
    view.translationY = -maxOf(lag, sunk)
    // Behind words that were asked for all at once it is gone until the page has come to it.
    if (hurried && !list.hasPendingAdapterUpdates()) {
      val room = (stage?.style?.itemGap ?: 0).toFloat()
      val under = if (pinned && motionAllowed()) way().toFloat() else 0f
      if (under <= room / 2) hurried = false
      view.alpha = if (hurried && room > 0) (1.5f - under / room).coerceIn(0f, 1f) else 1f
    }
  }

  /** How fast the page moves after the end, in px a second. */
  private var pace = 0f

  private fun follow(dt: Float): Boolean {
    val far = if (!pinned || list.scrollState == RecyclerView.SCROLL_STATE_DRAGGING) 0 else way()
    if (far <= 0) {
      pace = 0f
      return false
    }
    if (jump || far > height || !motionAllowed()) {
      pace = 0f
      list.scrollToPosition((adapter?.itemCount ?: 1) - 1)
      return false
    }
    // After the end like something on a soft spring: a new line lifts the page, it does not
    // kick it, and before a large card the page first has to gather speed.
    val time = dt.coerceAtLeast(0.001f)
    // While words come it follows closer than the figure glides, or the figure sinks into the field.
    val close = if (writing) 24f else 14f
    pace = minOf(pace + (stage?.style?.px(GATHER) ?: 0) * time, far * (1 - exp(-time * close)) / time)
    val step = ceil(pace * time).toInt().coerceIn(1, far)
    list.scrollBy(0, step)
    val on = step < far && list.canScrollVertically(1)
    if (!on) pace = 0f
    return on
  }

  fun scrollToEnd(animated: Boolean) {
    pinned = true
    fresh = false
    val count = adapter?.itemCount ?: return
    if (count == 0) return
    list.stopScroll()
    if (!animated || !motionAllowed()) {
      jump = true
      list.scrollToPosition(count - 1)
    } else if (distance() > height * 2) {
      // From far away only the last bit is a way one can follow.
      list.scrollToPosition(count - 1)
      list.scrollBy(0, -height / 2)
    }
    requestLayout()
    wake()
    showBelow()
  }

  /** So far from the lower edge the button has its place, above the field. */
  private var rest = 0f
  private var leap: ValueAnimator? = null
  private var off = 0f

  /** Above the field, and above the buttons of a card that stand there. */
  private fun placeBelow() {
    val button = below ?: return
    val style = stage?.style ?: return
    if (button.height == 0) return
    val spans = (0 until list.childCount).mapNotNull { n ->
      val view = (list.getChildAt(n) as? ProposalRowView)?.foot ?: return@mapNotNull null
      val box = Rect(0, 0, view.width, view.height)
      offsetDescendantRectToMyCoords(view, box)
      box.top.toFloat()..box.bottom.toFloat()
    }
    val top = clearOf(button.top - rest, button.height.toFloat(), style.dp(8f), spans)
    val old = button.translationY - off
    val new = top - button.top
    // It goes along with the page, and only a leap over the buttons is a movement of its own.
    if (button.visibility == VISIBLE && abs(new - old) > button.height && motionAllowed()) {
      leap?.cancel()
      val from = button.translationY - new
      leap = ValueAnimator.ofFloat(from, 0f).apply {
        duration = 220
        interpolator = EASE
        addUpdateListener {
          val now = it.animatedValue as Float
          button.translationY += now - off
          off = now
        }
        start()
      }
      off = from
    }
    button.translationY = new + off
  }

  private fun showBelow() {
    val button = below ?: return
    if (pinned) fresh = false
    placeBelow()
    button.set(!pinned && distance() > if (fresh) near else height, fresh)
  }

  private fun older() {
    val setup = setup ?: return
    if (!setup.hasOlder || asked || !opened) return
    if (lines.findFirstVisibleItemPosition() > 6) return
    asked = true
    main.post { out.older() }
  }

  // ---------------------------------------------------------------- keyboard

  private var lift = 0f
  private var riding = false
  private var speed = 0f

  /** How far the keyboard reaches into this view, which need not end where the window does. */
  private fun covered(insets: WindowInsetsCompat?): Float {
    val ime = insets?.getInsets(WindowInsetsCompat.Type.ime())?.bottom ?: 0
    if (ime == 0) return 0f
    getLocationInWindow(spot)
    val under = rootView.height - (spot[1] + height)
    return (ime - under).coerceAtLeast(0).toFloat()
  }

  private val spot = IntArray(2)

  private inner class Keyboard : WindowInsetsAnimationCompat.Callback(DISPATCH_MODE_CONTINUE_ON_SUBTREE) {
    override fun onPrepare(animation: WindowInsetsAnimationCompat) {
      if (animation.typeMask and WindowInsetsCompat.Type.ime() != 0) riding = true
    }

    override fun onProgress(
      insets: WindowInsetsCompat, running: MutableList<WindowInsetsAnimationCompat>
    ): WindowInsetsCompat {
      if (riding) raise(covered(insets))
      return insets
    }

    override fun onEnd(animation: WindowInsetsAnimationCompat) {
      if (animation.typeMask and WindowInsetsCompat.Type.ime() == 0) return
      riding = false
      raise(covered(ViewCompat.getRootWindowInsets(this@ChatView)))
    }
  }

  /** For when nobody tells how the keyboard moves: go after it. */
  private fun slide(now: Long, dt: Float): Boolean {
    if (riding) return false
    val goal = covered(ViewCompat.getRootWindowInsets(this))
    val far = goal - lift
    if (abs(far) < 1f || !motionAllowed()) {
      if (far != 0f) raise(goal)
      speed = 0f
      return false
    }
    var left = dt
    var at = lift
    while (left > 0f) {
      val h = left.coerceAtMost(0.004f)
      speed += (900f * (goal - at) - 60f * speed) * h
      at += speed * h
      left -= h
    }
    raise(at)
    return true
  }

  private fun raise(to: Float) {
    if (lift == to) return
    lift = to
    place()
  }

  /** Where the end of the text stands, and with it everything above. */
  private fun place() {
    val setup = setup ?: return
    val style = stage?.style ?: return
    val composer = composer ?: return
    val foot = max(style.dp(setup.insets.bottom), lift + if (lift > 0f) style.dp(8f) else 0f)
    composer.translationY = -foot
    val bottom = (foot + composer.height + style.px(24f)).roundToInt()
    val top = style.px(setup.insets.top)
    val by = bottom - list.paddingBottom
    if (by != 0 || top != list.paddingTop) {
      val end = distance()
      list.setPadding(0, top, 0, bottom)
      if (by != 0 && end != Int.MAX_VALUE && adapter?.itemCount != 0) {
        if (pinned) distance().let { if (it > 0 || by < 0) list.scrollBy(0, it) } else list.scrollBy(0, by)
      }
    }
    rest = foot + composer.height + style.dp(12f)
    placeBelow()
    empty?.let { it.foot = bottom }
    invalidate()
  }

  override fun grown() {
    requestLayout()
  }

  // ---------------------------------------------------------------- layout

  /**
   * React does not listen when a native view wants to be laid out again. So this one does it
   * itself, in the same frame, just before it is drawn.
   */
  private val before = ViewTreeObserver.OnPreDrawListener {
    if (isLayoutRequested && width > 0 && height > 0) {
      measure(exactly(width), exactly(height))
      layout(left, top, right, bottom)
    }
    glide()
    if (!riding && covered(ViewCompat.getRootWindowInsets(this)) != lift) wake()
    true
  }

  override fun requestLayout() {
    super.requestLayout()
    invalidate()
  }

  override fun onAttachedToWindow() {
    super.onAttachedToWindow()
    viewTreeObserver.addOnPreDrawListener(before)
    MoonSurface.listeners.add(surfaced)
    surfaced()
    wake()
  }

  override fun onDetachedFromWindow() {
    viewTreeObserver.removeOnPreDrawListener(before)
    MoonSurface.listeners.remove(surfaced)
    removeCallbacks(frame)
    awake = false
    super.onDetachedFromWindow()
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val height = MeasureSpec.getSize(heightMeasureSpec)
    setMeasuredDimension(width, height)
    composer?.measure(exactly(width), MeasureSpec.makeMeasureSpec(height, MeasureSpec.AT_MOST))
    list.measure(exactly(width), exactly(height))
    empty?.let { if (it.visibility == VISIBLE) it.measure(exactly(width), exactly(height)) }
    below?.measure(
      MeasureSpec.makeMeasureSpec(width, MeasureSpec.AT_MOST), MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
    )
  }

  override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
    val composer = composer ?: return
    composer.layout(0, height - composer.measuredHeight, width, height)
    val old = list.paddingBottom
    place()
    if (old != list.paddingBottom) list.measure(exactly(width), exactly(height))
    list.layout(0, 0, width, height)
    empty?.let { if (it.visibility == VISIBLE) it.layout(0, 0, width, height) }
    below?.let {
      val x = (width - it.measuredWidth) / 2
      it.layout(x, height - it.measuredHeight, x + it.measuredWidth, height)
      placeBelow()
    }
    if (jump) {
      // The first picture is already the end of the conversation.
      jump = false
      repeat(3) {
        val far = distance()
        if (far == Int.MAX_VALUE) {
          list.scrollToPosition((adapter?.itemCount ?: 1) - 1)
          list.measure(exactly(width), exactly(height))
          list.layout(0, 0, width, height)
        } else if (far > 0) {
          list.scrollBy(0, far)
        }
      }
    }
    if (pinned) wake()
    if (changed) stage?.prepare(adapter?.rows ?: emptyList(), width, layouts)
  }

  // ---------------------------------------------------------------- drawing

  private val shade = Paint()
  private var footShade: Shader? = null
  private var headShade: Shader? = null
  private var fadeKey = 0
  private val place = android.graphics.Matrix()

  override fun drawChild(canvas: Canvas, child: View, drawingTime: Long): Boolean {
    val more = super.drawChild(canvas, child, drawingTime)
    if (child === list) edges(canvas)
    return more
  }

  /** The text goes out softly under the composer and under whatever stands at the top. */
  private fun edges(canvas: Canvas) {
    val style = stage?.style ?: return
    val composer = composer ?: return
    val ground = style.colors.background
    if (fadeKey != ground) {
      fadeKey = ground
      footShade = LinearGradient(
        0f, 0f, 0f, 1f, intArrayOf(ground.faded(0f), ground.faded(0.86f), ground), floatArrayOf(0f, 0.7f, 1f),
        Shader.TileMode.CLAMP
      )
      headShade = LinearGradient(
        0f, 0f, 0f, 1f, intArrayOf(ground, ground.faded(0.86f), ground.faded(0f)), floatArrayOf(0f, 0.4f, 1f),
        Shader.TileMode.CLAMP
      )
    }
    val from = composer.top + composer.translationY - style.dp(22f)
    place.setScale(1f, style.dp(44f))
    place.postTranslate(0f, from)
    footShade?.setLocalMatrix(place)
    shade.shader = footShade
    canvas.drawRect(0f, from, width.toFloat(), height.toFloat(), shade)
    val top = list.paddingTop.toFloat()
    if (top > 0f) {
      place.setScale(1f, top)
      headShade?.setLocalMatrix(place)
      shade.shader = headShade
      canvas.drawRect(0f, 0f, width.toFloat(), top, shade)
    }
  }

  override fun dispatchDraw(canvas: Canvas) {
    super.dispatchDraw(canvas)
    fly(canvas)
  }

  // ---------------------------------------------------------------- sending

  /** The text on its way from the field to its bubble. */
  private class Flight(
    val id: String, val from: RectF, val textX: Float, val textY: Float, val old: android.text.Layout?, val began: Long
  )

  private var flight: Flight? = null
  private val box = RectF()

  override fun send(text: String, files: List<ChatFile>) = send(text, files, composer)

  private fun send(text: String, files: List<ChatFile>, from: ComposerView?) {
    val id = UUID.randomUUID().toString()
    if (from != null && motionAllowed()) {
      val y = from.top + from.translationY
      val field = from.field
      flight = Flight(
        id, RectF(from.box).apply { offset(0f, y) }, field.left.toFloat(), y + field.top - field.scrollY,
        // The field empties itself at once: keep what it looked like.
        android.text.StaticLayout.Builder.obtain(
          text, 0, text.length, stage!!.style.field.paint, field.width.coerceAtLeast(1)
        ).setIncludePad(false).setLineSpacing(
          stage!!.style.field.lineHeight - stage!!.style.field.paint.getFontMetricsInt(null).toFloat(), 1f
        ).build(),
        SystemClock.uptimeMillis()
      )
    }
    from?.clear()
    local[id] = Item.Mine(id, text, null, Item.Mine.State.SENDING, inOrder(files))
    lateSoon(id)
    confirmed()
    eager = SystemClock.uptimeMillis()
    main.postDelayed({
      if (eager != 0L && SystemClock.uptimeMillis() - eager >= PATIENCE - 50) {
        eager = 0L
        presence()
      }
    }, PATIENCE)
    opened = true
    pinned = true
    fresh = false
    show()
    presence()
    showBelow()
    wake()
    out.send(id, text, files.map { it.id })
  }

  /** "Sending" is worth a word only when it takes long. */
  private fun lateSoon(id: String) {
    if (id in late) return
    main.postDelayed({
      val mine = local[id] ?: entries[id]?.item as? Item.Mine
      if (mine?.state == Item.Mine.State.SENDING && late.add(id)) {
        entries[id]?.let {
          it.rows = flat?.rows(it.item, true) ?: it.rows
          it.gap = -1
        }
        show()
        wake()
      }
    }, 1200)
  }

  private fun land() {
    val id = flight?.id
    flight = null
    for (i in 0 until list.childCount) (list.getChildAt(i) as? MineRowView)?.let { if (it.tag == id) it.hidden = false }
  }

  private fun fly(canvas: Canvas) {
    val flight = flight ?: return
    val stage = stage ?: return
    val style = stage.style
    val t = (SystemClock.uptimeMillis() - flight.began) / FLIGHT
    var row: MineRowView? = null
    for (i in list.childCount - 1 downTo 0) {
      val view = list.getChildAt(i)
      if (view is MineRowView && view.tag == flight.id) row = view
    }
    val text = row?.text
    if (t >= OVER || row == null || text == null) {
      if (t < 0.2f) return postInvalidateOnAnimation()
      row?.hidden = false
      this.flight = null
      return
    }
    val up = Spring.getInterpolation(t)
    val across = up
    val b = row.bubble
    val bx = b.left + row.left
    val by = b.top + row.top
    box.set(
      lerp(flight.from.left, bx, across),
      lerp(flight.from.top, by, up),
      lerp(flight.from.right, b.right + row.left, across),
      lerp(flight.from.bottom, by + b.height(), up)
    )
    val r = minOf(lerp(style.dp(style.theme.field), style.dp(style.theme.bubble), across), box.height() / 2)
    shade.shader = null
    shade.isAntiAlias = true
    shade.color = style.colors.raised
    if (t < 0.34f) canvas.drawRoundRect(box, r, r, shade)
    stage.mine.draw(canvas, box, r, (t * 3f).coerceAtMost(1f))
    glint(canvas, style, r, (t * FLIGHT - 230f) / 480f)
    val x = lerp(flight.textX, bx + row.padX, across)
    val y = lerp(flight.textY, by + row.lead + row.padY, up)
    canvas.save()
    canvas.clipRect(box)
    if (row.lead > 0) {
      canvas.saveLayerAlpha(box, (255 * (t * 2f).coerceAtMost(1f)).roundToInt())
      row.files(canvas, box.left, box.top)
      canvas.restore()
    }
    val swap = (t * 4f).coerceAtMost(1f)
    if (swap < 1f && flight.old != null) {
      canvas.saveLayerAlpha(box, (255 * (1 - swap)).roundToInt())
      canvas.translate(x, y)
      flight.old.draw(canvas)
      canvas.restore()
    }
    if (swap < 1f) canvas.saveLayerAlpha(box, (255 * swap).roundToInt())
    text.draw(canvas, x, y, 0, shade)
    canvas.restoreToCount(canvas.saveCount - if (swap < 1f) 2 else 1)
    postInvalidateOnAnimation()
  }

  /** The rest of the text at once; the host is asked only while it has something to stop. */
  override fun stop() {
    hurry()
    if (setup?.composer?.canStop == true) out.stop()
  }

  /** Whoever taps the page or reads back does not wait for the words either. */
  private fun hurry() {
    if (!writing) return
    for ((id, stream) in streams) {
      if (id !in entries || !stream.busy) continue
      stream.reveal.all(stream.rows)
      stream.cut = stream.rows
    }
    hurried = true
    show()
    wake()
  }
  private val light = Paint(Paint.ANTI_ALIAS_FLAG)

  /** A light goes over the bubble once when it has been sent. */
  private fun glint(canvas: Canvas, style: Style, radius: Float, t: Float) {
    if (t <= 0f || t >= 1f) return
    val strong = if (t < 0.35f) t / 0.35f else (1 - t) / 0.65f
    light.shader = android.graphics.RadialGradient(
      box.left + box.width() * 0.15f, box.top, max(box.width(), box.height()) * 0.9f,
      style.colors.aurora.last().faded(0.55f), style.colors.aurora.last().faded(0f), Shader.TileMode.CLAMP
    )
    light.alpha = (255 * strong * strong * (3 - 2 * strong)).roundToInt()
    canvas.drawRoundRect(box, radius, radius, light)
  }

  override fun attach(id: String?) = out.attach(id)
  override fun paste(files: List<Map<String, String>>) = out.paste(files)
  override fun open(file: ChatFile) = out.file(file.id, null)
  override fun remove(file: ChatFile) = out.fileRemove(file.id)
  override fun retry(file: ChatFile) = out.fileRetry(file.id)
  override fun choose(id: String, value: String) = out.choice(id, value)
  override fun draft(text: String) = out.draft(text)

  /** [notSent]: the message that did not go. Its bubble was drawn here, and the host never had it. */
  fun setDraft(text: String, notSent: String) {
    if (local.remove(notSent) != null) {
      late.remove(notSent)
      if (flight?.id == notSent) flight = null
      eager = 0L
      show()
      presence()
      wake()
    }
    composer?.restore(text)
  }

  fun focusField() {
    composer?.focusField()
  }

  // ---------------------------------------------------------------- what rows ask for

  override fun link(url: String) = out.link(url)
  override fun open(item: String, file: ChatFile) = out.file(file.id, item)

  private var pictures: Map<String, String> = emptyMap()
  private val wanted = HashSet<String>()
  private val missing = LinkedHashSet<String>()

  fun pictures(next: Map<String, String>) {
    if (next == pictures) return
    pictures = next
    // One that is there, or could not be had, may be asked for again when it is gone from the list.
    wanted.removeAll(next.keys)
    for (i in 0 until list.childCount) (list.getChildAt(i) as? MineRowView)?.invalidate()
  }

  /** What comes into sight in one turn of the loop is asked for together, and once. */
  override fun picture(file: ChatFile): String? {
    (file.uri ?: pictures[file.id])?.let { return it }
    if (wanted.add(file.id)) {
      if (missing.isEmpty()) {
        main.post {
          val all = missing.toList()
          missing.clear()
          out.missing(all)
        }
      }
      missing.add(file.id)
    }
    return null
  }
  override fun action(item: String, action: String) = out.action(item, action)
  override fun answer(question: String, answers: List<Answer>) {
    composer?.let { context.getSystemService(android.view.inputmethod.InputMethodManager::class.java)?.hideSoftInputFromWindow(windowToken, 0) }
    out.answer(question, answers)
  }
  override fun retry(id: String) = out.retry(id)

  override fun resized(key: String) {
    // One reads what one has opened: it must not slide away under the finger.
    pinned = false
    wake()
  }

  override fun copy(text: String) {
    context.getSystemService(ClipboardManager::class.java)?.setPrimaryClip(ClipData.newPlainText(null, text))
  }

  override fun menu(row: Row, view: View, x: Float, y: Float) {
    val stage = stage ?: return
    val item = local[row.item] ?: entries[row.item]?.item
    val all = when (item) {
      is Item.Mine -> item.text
      is Item.Reply -> item.plain.ifEmpty { streams[item.id]?.blocks?.let(::plainText) ?: plainText(item.blocks) }
      is Item.Work -> item.steps.joinToString("\n") { listOfNotNull(it.label, it.detail).joinToString("  ") }
      is Item.Card -> (listOf(item.title) + item.parts.map(::plainText)).joinToString("\n\n")
      else -> return
    }
    if (all.isBlank()) return
    val part = when (row) {
      is Row.Text -> plain(row.spans)
      is Row.Code -> row.text
      else -> all
    }
    view.performHapticFeedback(HapticFeedbackConstants.LONG_PRESS)
    val words = stage.words
    val choices = ArrayList<Pair<String, () -> Unit>>()
    choices.add(words["copy"] to { copy(all) })
    choices.add(words["share"] to { share(all) })
    if (setup?.composer?.enabled == true) choices.add(words["quote"] to { quote(part) })
    Menu(stage, choices).show(view, x, y)
  }

  private fun share(text: String) {
    val intent = Intent(Intent.ACTION_SEND).setType("text/plain").putExtra(Intent.EXTRA_TEXT, text)
    context.startActivity(Intent.createChooser(intent, null).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
  }

  private fun quote(text: String) {
    val composer = composer ?: return
    val short = if (text.length > 400) text.take(400).trimEnd() + "…" else text
    val quoted = short.trim().lines().joinToString("\n") { "> $it" } + "\n\n"
    composer.write(quoted + composer.field.text)
    out.draft(composer.field.text.toString())
    composer.focusField()
  }

  // ---------------------------------------------------------------- the list

  private inner class Page(context: Context) : RecyclerView(context) {
    init {
      overScrollMode = OVER_SCROLL_IF_CONTENT_SCROLLS
      isFocusable = false
      // A field in a question asks to be seen; the chat itself decides where the page stands.
      descendantFocusability = FOCUS_AFTER_DESCENDANTS
    }

    @SuppressLint("ClickableViewAccessibility")
    override fun onTouchEvent(e: MotionEvent): Boolean {
      if (e.actionMasked == MotionEvent.ACTION_DOWN) this@ChatView.parent?.requestDisallowInterceptTouchEvent(false)
      return super.onTouchEvent(e)
    }
  }

  companion object {
    private const val FLIGHT = 420f

    /** In flights: until the light has gone over it too. */
    private const val OVER = 1.7f
    private const val NEAR_ROWS = 40

    /** How quickly the page gathers speed, in dp a second for every second. */
    private const val GATHER = 30000f
    private const val PATIENCE = 10_000L
    val EASE = PathInterpolator(0.22f, 1f, 0.36f, 1f)
    private val layouts = Executors.newSingleThreadExecutor { Thread(it, "karmax-chat-text") }
  }
}

fun plainText(blocks: List<Block>): String = blocks.joinToString("\n\n") { block ->
  when (block) {
    is Block.Heading -> plain(block.spans)
    is Block.Text -> plain(block.spans)
    is Block.Bullets -> block.items.joinToString("\n") { "  ".repeat(it.depth) + it.marker + " " + plain(it.spans) }
    is Block.Code -> block.text
    is Block.Quote -> plainText(block.blocks)
    is Block.Table -> (listOf(block.head) + block.rows).joinToString("\n") { it.joinToString("\t", transform = ::plain) }
    is Block.Rule -> "———"
  }
}

fun plainText(part: Part): String = when (part) {
  is Part.Text -> part.text
  is Part.Before -> part.text
  is Part.After -> part.text
  is Part.Facts -> part.facts.joinToString("\n") { (name, value) -> "$name: $value" }
  is Part.Link -> part.title
}
