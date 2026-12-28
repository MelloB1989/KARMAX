package expo.modules.karmaxchat

import android.annotation.SuppressLint
import android.content.ClipData
import android.graphics.Canvas
import android.graphics.Paint
import android.graphics.Path
import android.graphics.RectF
import android.net.Uri
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.text.Editable
import android.text.InputType
import android.text.TextWatcher
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputMethodManager
import android.webkit.MimeTypeMap
import android.widget.EditText
import android.widget.TextView
import androidx.appcompat.widget.AppCompatEditText
import androidx.core.view.ContentInfoCompat
import androidx.core.view.ViewCompat
import java.io.File
import java.util.UUID
import kotlin.concurrent.thread
import kotlin.math.abs
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

data class Composer(
  val placeholder: String,
  val enabled: Boolean,
  val canStop: Boolean,
  val canAttach: Boolean,
  val note: String?,
  val max: Int?,
  val draft: String?,
  /** With these the plus opens a menu. */
  val attach: List<AttachOption> = emptyList(),
  val files: List<FieldFile> = emptyList(),
  val choices: List<Choice> = emptyList()
)

data class ChoiceOption(val id: String, val label: String, val note: String?)

data class Choice(val id: String, val label: String, val value: String?, val options: List<ChoiceOption>)

/** The field and its one button. It grows with the text up to six lines and then scrolls. */
@SuppressLint("ViewConstructor")
class ComposerView(private val stage: Stage, private val events: Events) : ViewGroup(stage.context) {
  interface Events : TrayView.Events {
    fun send(text: String, files: List<ChatFile>)
    fun stop()
    fun attach(id: String?)
    fun paste(files: List<Map<String, String>>)
    fun choose(id: String, value: String)
    fun draft(text: String)
    fun grown()
  }

  private val style = stage.style
  private var state = Composer("", true, false, false, null, null, null)
  private val note: TextView = stage.label("", style.fact)
  private val count: TextView = stage.label("", style.fact)
  private val button = SendButton()
  private val plus = PlusButton()
  private val tray = TrayView(stage, events)
  private val choice = RollLabel(stage, style.fact).apply {
    background = ripple(style, 0, style.dp(24f))
    accessibilityDelegate = AsButton
    setOnClickListener { choose() }
  }
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)

  /** The ground of the field in this view. */
  val box = RectF()

  /** AppCompat's: below Android 12 a plain one does not hand over the pictures that are pasted. */
  val field: EditText = AppCompatEditText(context).apply {
    dress(style.field)
    setHintTextColor(style.colors.muted)
    background = null
    gravity = android.view.Gravity.CENTER_VERTICAL
    setPadding(0, 0, 0, 0)
    minHeight = 0
    minimumHeight = 0
    maxLines = LINES
    inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_CAP_SENTENCES or
      InputType.TYPE_TEXT_FLAG_MULTI_LINE or InputType.TYPE_TEXT_FLAG_AUTO_CORRECT
    imeOptions = EditorInfo.IME_FLAG_NO_EXTRACT_UI or EditorInfo.IME_FLAG_NO_FULLSCREEN
    tint(style)
  }

  init {
    elevation = style.dp(8f)
    if (android.os.Build.VERSION.SDK_INT >= 28) {
      outlineAmbientShadowColor = SHADOW
      outlineSpotShadowColor = SHADOW
    }
    outlineProvider = object : android.view.ViewOutlineProvider() {
      override fun getOutline(view: View, outline: android.graphics.Outline) {
        if (!state.enabled || box.isEmpty) return outline.setEmpty()
        outline.setRoundRect(
          box.left.toInt(), box.top.toInt(), box.right.toInt(), box.bottom.toInt(), style.dp(style.theme.field)
        )
      }
    }
    field.setOnFocusChangeListener { _, _ -> invalidate() }
  }

  /** Named by `send` and still in what the host gives: no longer here. */
  private val gone = HashSet<String>()
  private var files: List<FieldFile> = emptyList()

  /** Send was pressed, and goes once the files are there. */
  private var waits = false

  private var shown = 0f
  private var since = 0L
  private var from = 0f
  private var goal = 0
  private var quiet = false

  /** The answer is still being written out here, whatever the host says. */
  var writing = false
    set(value) {
      if (field == value) return
      field = value
      refresh()
    }

  private val stops get() = state.canStop || writing

  private val tell = Runnable { events.draft(field.text.toString()) }

  init {
    setWillNotDraw(false)
    clipChildren = false
    addView(field)
    addView(button)
    addView(plus)
    addView(tray)
    addView(choice)
    addView(note)
    addView(count)
    field.addTextChangedListener(object : TextWatcher {
      override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
      override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
      override fun afterTextChanged(s: Editable) {
        refresh()
        if (!quiet) {
          removeCallbacks(tell)
          postDelayed(tell, 250)
        }
      }
    })
    ViewCompat.setOnReceiveContentListener(field, arrayOf("image/*")) { _, content ->
      if (state.canAttach) pasted(content) else content
    }
    // A keyboard at a tablet: Enter sends, Shift+Enter makes a line.
    field.setOnKeyListener { _, code, event ->
      if (code == android.view.KeyEvent.KEYCODE_ENTER && !event.isShiftPressed &&
        event.source and android.view.InputDevice.SOURCE_KEYBOARD == android.view.InputDevice.SOURCE_KEYBOARD &&
        event.device?.isVirtual == false
      ) {
        if (event.action == android.view.KeyEvent.ACTION_DOWN) press()
        true
      } else {
        false
      }
    }
  }

  fun set(next: Composer) {
    val first = state.placeholder.isEmpty() && field.text.isEmpty()
    if (first && !next.draft.isNullOrEmpty()) write(next.draft)
    state = next
    field.hint = next.placeholder
    field.visibility = if (next.enabled) VISIBLE else GONE
    button.visibility = if (next.enabled) VISIBLE else GONE
    plus.visibility = if (next.enabled && next.canAttach) VISIBLE else GONE
    choice.visibility = if (low) VISIBLE else GONE
    choice.set(
      next.choices.mapNotNull { c -> c.options.find { it.id == c.value }?.label }
        .ifEmpty { next.choices.map { it.label } }.joinToString(", ")
    )
    showFiles()
    invalidate()
    if (waits && next.enabled && sendingOf(files) == Upload.READY) post { if (waits) press() }
  }

  private fun showFiles() {
    gone.retainAll(state.files.map { it.file.id }.toSet())
    files = state.files.filter { it.file.id !in gone }
    if (sendingOf(files) == Upload.FAILED) waits = false
    tray.set(files)
    tray.visibility = if (state.enabled && files.isNotEmpty()) VISIBLE else GONE
    refresh()
  }

  /**
   * The words of a message that did not go, and what it took along. What waited for its files
   * here does not go with them: nobody pressed for that.
   */
  fun restore(text: String) {
    waits = false
    gone.clear()
    write(text)
    showFiles()
  }

  /** Pictures from the clipboard or the keyboard become files of our own; the rest is for the field. */
  private fun pasted(content: ContentInfoCompat): ContentInfoCompat? {
    val resolver = context.contentResolver
    val parts = content.partition { item: ClipData.Item ->
      item.uri?.let { resolver.getType(it) }?.startsWith("image/") == true
    }
    val pictures = parts.first ?: return content
    // Whoever takes it over may delete it there.
    val folder = File(context.cacheDir, "karmax-chat")
    thread {
      val made = (0 until pictures.clip.itemCount).mapNotNull { i ->
        runCatching {
          val uri = pictures.clip.getItemAt(i).uri
          val type = resolver.getType(uri) ?: "image/png"
          val end = MimeTypeMap.getSingleton().getExtensionFromMimeType(type) ?: "png"
          folder.mkdirs()
          val file = File(folder, UUID.randomUUID().toString() + "." + end)
          resolver.openInputStream(uri)!!.use { from -> file.outputStream().use { from.copyTo(it) } }
          mapOf("uri" to Uri.fromFile(file).toString(), "name" to "image.$end", "type" to type)
        }.getOrNull()
      }
      // Not this view's own `post`: with another look there is another view by then.
      if (made.isNotEmpty()) Handler(Looper.getMainLooper()).post { events.paste(made) }
    }
    return parts.second
  }

  /** Puts text into the field without telling anybody that it was typed. */
  fun write(text: String) {
    quiet = true
    field.setText(text)
    field.setSelection(field.text.length)
    quiet = false
  }

  fun take(from: ComposerView) {
    write(from.field.text.toString())
    gone.addAll(from.gone)
    waits = from.waits
    set(from.state.copy(draft = null))
  }

  fun takeFocus(from: ComposerView) {
    if (!from.field.hasFocus()) return
    val start = from.field.selectionStart
    val end = from.field.selectionEnd
    field.requestFocus()
    if (start >= 0 && maxOf(start, end) <= field.length()) field.setSelection(start, end)
  }

  fun focusField() {
    if (!state.enabled) return
    field.requestFocus()
    context.getSystemService(InputMethodManager::class.java)?.showSoftInput(field, 0)
  }

  private val text get() = field.text.toString().trim()

  private fun refresh() {
    val length = text.length
    val max = state.max
    val near = max != null && length > max * 0.9f
    count.visibility = if (near && state.enabled) VISIBLE else GONE
    if (near) {
      count.text = "$length / $max"
      count.setTextColor(if (length > max!!) style.colors.broken else style.colors.muted)
    }
    val empty = length == 0 && files.isEmpty()
    if (empty) waits = false
    button.set(stops = empty && stops, on = if (empty) stops else max == null || length <= max)
    val said = when {
      !state.note.isNullOrEmpty() || !state.enabled -> state.note
      waits -> stage.words["filesWait"]
      sendingOf(files) == Upload.FAILED -> stage.words["filesFailed"]
      else -> null
    }
    if (note.text.toString() != (said ?: "")) note.text = said ?: ""
    note.visibility = if (said != null) VISIBLE else GONE
    requestLayout()
  }

  private fun press() {
    // The chat may have closed since: what waited goes when it is open again.
    if (!state.enabled) return
    val text = text
    when {
      text.isEmpty() && files.isEmpty() -> if (stops) events.stop()
      state.max?.let { text.length > it } == true -> Unit
      sendingOf(files) != Upload.READY -> {
        // A second press takes it back.
        waits = sendingOf(files) == Upload.WAITING && !waits
        refresh()
      }
      else -> {
        waits = false
        val sent = files.map { it.file }
        gone.addAll(sent.map { it.id })
        events.send(text, sent)
        showFiles()
      }
    }
  }

  /** Called when the text has been taken over by its bubble. */
  fun clear() {
    removeCallbacks(tell)
    write("")
    events.draft("")
  }

  private val inset get() = style.px(8f)
  private val round get() = style.px(36f)

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val side = side(width)
    val inner = width - 2 * side
    val free = MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
    var top = 0
    if (note.visibility == VISIBLE) {
      note.measure(exactly(inner - 2 * style.px(16f)), free)
      top += note.measuredHeight + style.px(if (state.enabled) 8f else 16f)
    }
    if (!state.enabled) {
      goal = 0
      shown = 0f
      return setMeasuredDimension(width, top)
    }
    button.measure(exactly(style.target), exactly(style.target))
    plus.measure(exactly(style.target), exactly(style.target))
    if (count.visibility == VISIBLE) count.measure(free, free)
    field.measure(exactly(inner - before - style.px(if (low) 20f else 52f)), free)
    val most = (style.field.lineHeight * (LINES + 0.4f)).toInt()
    val lines = min(field.measuredHeight, most)
    if (low) {
      choice.measure(
        MeasureSpec.makeMeasureSpec(inner - 2 * style.px(52f), MeasureSpec.AT_MOST), exactly(row)
      )
    }
    if (tray.visibility == VISIBLE) tray.measure(exactly(inner - 2 * style.px(12f)), free)
    val next = lead + max(lines + 2 * style.px(15f), style.px(52f)) + if (low) row - style.px(8f) else 0
    if (goal == 0 || !motionAllowed()) {
      goal = next
      shown = next.toFloat()
    } else if (next != goal) {
      goal = next
      from = shown
      since = SystemClock.uptimeMillis()
    }
    if (shown != goal.toFloat()) {
      val t = ((SystemClock.uptimeMillis() - since) / 180f).coerceIn(0f, 1f)
      shown = lerp(from, goal.toFloat(), 1 - (1 - t) * (1 - t) * (1 - t))
      if (t == 1f) shown = goal.toFloat()
      postOnAnimation {
        requestLayout()
        events.grown()
      }
    }
    setMeasuredDimension(width, top + shown.roundToInt())
  }

  /** With something to choose the field has a second row, and the text the whole width. */
  private val low get() = state.enabled && state.choices.isNotEmpty()

  /** What the files take above the text. */
  private val lead get() = if (tray.visibility == VISIBLE) style.px(12f) + tray.measuredHeight else 0
  private val row get() = if (low) max(style.target, style.fact.lineHeight + style.px(16f)) else 0

  /** From the edge of the field to its text. */
  private val before get() = style.px(if (state.canAttach && !low) 48f else 20f)

  private fun choose() {
    popup(stage, choice, choice.width / 2f, 0f) { column, close ->
      if (state.canStop) column.below(stage.menuHead(stage.words["nextAnswer"]))
      for (one in state.choices) {
        column.below(stage.menuHead(one.label))
        for (option in one.options) {
          column.below(
            stage.menuRow(option.label, option.note, option.id == one.value) {
              close()
              if (option.id != one.value) events.choose(one.id, option.id)
            }
          )
        }
      }
    }
  }

  private fun side(width: Int) = max(style.px(12f), stage.side(width) - style.px(8f))

  override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
    val side = side(width)
    if (note.visibility == VISIBLE) {
      note.layout(side + style.px(16f), 0, side + style.px(16f) + note.measuredWidth, note.measuredHeight)
    }
    if (!state.enabled) return box.setEmpty()
    box.set(side.toFloat(), height - shown, (width - side).toFloat(), height.toFloat())
    invalidateOutline()
    val x = side + before
    val text = goal - lead - if (low) row - style.px(8f) else 0
    if (tray.visibility == VISIBLE) {
      val from = side + style.px(12f)
      val above = box.top.roundToInt() + style.px(12f)
      tray.layout(from, above, from + tray.measuredWidth, above + tray.measuredHeight)
    }
    // It has its last height at once and only the ground grows, or the text would scroll in it.
    val room = min(field.measuredHeight, (style.field.lineHeight * (LINES + 0.4f)).toInt())
    val y = box.top.roundToInt() + lead + (text - room) / 2
    if (room >= field.measuredHeight && field.scrollY != 0) field.scrollTo(0, 0)
    field.layout(x, y, x + field.measuredWidth, y + room)
    val extra = (style.target - round) / 2
    val right = width - side - inset + extra
    val bottom = height - inset + extra
    button.layout(right - style.target, bottom - style.target, right, bottom)
    plus.layout(side, bottom - style.target, side + style.target, bottom)
    if (low) {
      val from = side + if (state.canAttach) style.px(44f) else style.px(8f)
      choice.layout(from, height - row, from + choice.measuredWidth, height)
    }
    if (count.visibility == VISIBLE) {
      val cx = width - side - inset - round / 2
      val cy = box.top.toInt() + lead + inset
      count.layout(cx - count.measuredWidth / 2, cy, cx + count.measuredWidth / 2 + 1, cy + count.measuredHeight)
      if (cy + count.measuredHeight > button.top + extra) count.offsetTopAndBottom(-count.measuredHeight - 2 * inset)
    }
  }

  override fun onDraw(canvas: Canvas) {
    if (!state.enabled) return
    val r = style.dp(style.theme.field)
    paint.color = style.colors.raised
    canvas.drawRoundRect(box, r, r, paint)
    val edge = if (field.isFocused) style.dp(1f) else style.dp(0.5f)
    line(paint, if (field.isFocused) style.colors.accent.faded(0.45f) else style.colors.text.faded(0.14f), edge)
    canvas.drawRoundRect(
      box.left + edge / 2, box.top + edge / 2, box.right - edge / 2, box.bottom - edge / 2,
      r - edge / 2, r - edge / 2, paint
    )
    paint.style = Paint.Style.FILL
  }

  override fun onTouchEvent(event: android.view.MotionEvent): Boolean {
    // The whole ground is the field.
    if (!state.enabled || !box.contains(event.x, event.y)) return false
    if (event.actionMasked == android.view.MotionEvent.ACTION_UP) focusField()
    return true
  }

  private inner class PlusButton : View(context) {
    private val paint = Paint(Paint.ANTI_ALIAS_FLAG)

    init {
      contentDescription = stage.words["attach"]
      accessibilityDelegate = AsButton
      background = ripple(style, 0, style.dp(24f))
      setOnClickListener {
        if (state.attach.isEmpty()) return@setOnClickListener events.attach(null)
        popup(stage, this, width / 2f, 0f) { column, close ->
          for (option in state.attach) {
            column.below(
              stage.menuRow(option.label, null, null) {
                close()
                events.attach(option.id)
              }
            )
          }
        }
      }
    }

    override fun onDraw(canvas: Canvas) {
      val s = style.dp(7f)
      line(paint, style.colors.muted, style.dp(1.75f))
      canvas.drawLine(width / 2f - s, height / 2f, width / 2f + s, height / 2f, paint)
      canvas.drawLine(width / 2f, height / 2f - s, width / 2f, height / 2f + s, paint)
    }
  }

  /** An arrow to send, a square to stop; one becomes the other. */
  private inner class SendButton : View(context) {
    private var stops = false
    private var on = false
    private var square = 0f
    private var light = 0f
    private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
    private val path = Path()
    private val box = RectF()

    init {
      accessibilityDelegate = AsButton
      setOnClickListener { press() }
      stateListAnimator = null
    }

    fun set(stops: Boolean, on: Boolean) {
      this.stops = stops
      this.on = on
      isEnabled = on
      contentDescription = stage.words[if (stops) "stop" else "send"]
      invalidate()
    }

    override fun setPressed(pressed: Boolean) {
      super.setPressed(pressed)
      val s = if (pressed) 0.94f else 1f
      animate().scaleX(s).scaleY(s).setDuration(120).start()
    }

    private fun near(now: Float, goal: Float): Float = when {
      !motionAllowed() || abs(goal - now) < 0.02f -> goal
      else -> {
        postInvalidateOnAnimation()
        now + (goal - now) * step
      }
    }

    private var last = 0L
    private var step = 1f

    override fun onDraw(canvas: Canvas) {
      val time = SystemClock.uptimeMillis()
      // As fast on a screen with 120 pictures a second as on one with 60.
      step = 1 - kotlin.math.exp(-(time - last).coerceIn(8, 40) / 55f)
      last = time
      square = near(square, if (stops) 1f else 0f)
      light = near(light, if (on) 1f else 0f)
      val c = style.colors
      val x = width / 2f
      val y = height / 2f
      val r = round / 2f
      if (light <= 0f) return
      canvas.scale(0.5f + 0.5f * light, 0.5f + 0.5f * light, x, y)
      paint.style = Paint.Style.FILL
      paint.color = c.accent.faded(light)
      canvas.drawCircle(x, y, r, paint)
      val ink = c.onAccent.faded(light)
      if (square > 0f) {
        val s = r * 0.32f * square
        box.set(x - s, y - s, x + s, y + s)
        paint.color = ink.faded(square)
        canvas.save()
        canvas.rotate(-90f * (1 - square), x, y)
        canvas.drawRoundRect(box, r * 0.1f, r * 0.1f, paint)
        canvas.restore()
      }
      if (square < 1f) {
        val s = r * 0.36f
        canvas.save()
        canvas.translate(0f, -r * 0.7f * square)
        canvas.scale(1 - 0.6f * square, 1 - 0.6f * square, x, y)
        path.rewind()
        path.moveTo(x, y + s * 1.05f)
        path.lineTo(x, y - s * 1.05f)
        path.moveTo(x - s * 0.88f, y - s * 0.17f)
        path.lineTo(x, y - s * 1.05f)
        path.lineTo(x + s * 0.88f, y - s * 0.17f)
        line(paint, ink.faded(1 - square), r * 0.125f)
        canvas.drawPath(path, paint)
        paint.style = Paint.Style.FILL
        canvas.restore()
      }
    }
  }

  init {
    ViewCompat.setAccessibilityLiveRegion(note, ViewCompat.ACCESSIBILITY_LIVE_REGION_POLITE)
  }

  companion object {
    private const val LINES = 6
    private const val SHADOW = 0x66050810
  }
}
