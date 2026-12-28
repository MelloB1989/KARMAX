package expo.modules.karmaxchat

import android.content.ActivityNotFoundException
import android.content.ClipData
import android.content.ContentResolver
import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.BitmapShader
import android.graphics.Canvas
import android.graphics.ImageDecoder
import android.graphics.Matrix
import android.graphics.Paint
import android.graphics.Path
import android.graphics.RectF
import android.graphics.Shader
import android.media.ExifInterface
import android.net.Uri
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.text.TextPaint
import android.text.TextUtils
import android.util.LruCache
import androidx.core.content.FileProvider
import java.io.File
import java.util.concurrent.Executors
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

data class ChatFile(val id: String, val name: String, val size: Double?, val type: String?, val uri: String?) {
  val picture get() = type?.startsWith("image/") == true
}

enum class Upload { WAITING, UPLOADING, READY, FAILED }

/** A file at the field. */
data class FieldFile(val file: ChatFile, val state: Upload, val progress: Float, val note: String?)

data class AttachOption(val id: String, val label: String)

/** What send does with the files at the field: `sendingOf` in src/files.ts. */
fun sendingOf(files: List<FieldFile>): Upload = when {
  files.any { it.state == Upload.FAILED } -> Upload.FAILED
  files.any { it.state != Upload.READY } -> Upload.WAITING
  else -> Upload.READY
}

/** Pictures first, in the order they came; `FilesBox` counts on it. */
fun inOrder(files: List<ChatFile>) = files.filter { it.picture } + files.filter { !it.picture }

/** `filesBox` in src/files.ts: the height is right before a picture is there. */
class FilesBox(files: List<ChatFile>, room: Float, style: Style) {
  val width = min(style.dp(if (room < style.dp(500f)) 240f else 360f), room)
  val frames = ArrayList<RectF>(files.size)
  val height: Float

  init {
    val gap = style.dp(6f)
    val card = cardHeight(style)
    val pictures = files.count { it.picture }
    val half = (width - gap) / 2
    var y = 0f
    for (n in 0 until pictures) {
      val last = n == pictures - 1
      // One that is left over has the whole row.
      val wide = last && n % 2 == 0
      val x = if (n % 2 == 1) half + gap else 0f
      val high = if (wide) (width * 0.72f).roundToInt().toFloat() else half
      frames.add(RectF(x, y, x + if (wide) width else half, y + high))
      if (last || n % 2 == 1) y += high + gap
    }
    repeat(files.size - pictures) {
      frames.add(RectF(0f, y, width, y + card))
      y += card + gap
    }
    height = max(y - gap, 0f)
  }
}

fun cardHeight(style: Style) = max(style.dp(56f), style.fact.lineHeight * 2 + style.dp(16f))

/** "1.4 MB", in thousands as the phones count. */
fun Words.size(bytes: Double?): String {
  if (bytes == null) return ""
  fun say(name: String, n: String) = with(name, "n" to n)
  if (bytes < 1000) return say("bytes", bytes.toInt().toString())
  if (bytes < 999_500) return say("kilobytes", (bytes / 1000).roundToInt().toString())
  val mega = bytes / 1_000_000
  val tenths = (mega * 10).roundToInt()
  return say(
    "megabytes",
    if (mega < 9.95 && tenths % 10 != 0) "${tenths / 10}.${tenths % 10}" else mega.roundToInt().toString()
  )
}

fun Words.named(name: String, file: ChatFile) = with(name, "name" to file.name)

/** Thumbnails of pictures that are on the device, read at the size they are shown at. */
object Pictures {
  private val cache = object : LruCache<String, Bitmap>(24 * 1024 * 1024) {
    override fun sizeOf(key: String, value: Bitmap) = value.byteCount
  }
  private val reader = Executors.newSingleThreadExecutor()
  private val main = Handler(Looper.getMainLooper())

  private fun key(uri: String, side: Int) = "$side $uri"

  fun known(uri: String, side: Int): Bitmap? = cache.get(key(uri, side))

  /** `side`: what its shorter side has at least, in pixels. `done` gets null for one that cannot be read. */
  fun load(context: Context, uri: String, side: Int, done: (Bitmap?) -> Unit) {
    val resolver = context.applicationContext.contentResolver
    reader.execute {
      val made = known(uri, side) ?: runCatching { read(resolver, Uri.parse(uri), side) }.getOrNull()
      if (made != null) cache.put(key(uri, side), made)
      main.post { done(made) }
    }
  }

  private fun read(resolver: ContentResolver, uri: Uri, side: Int): Bitmap? {
    if (Build.VERSION.SDK_INT >= 28) {
      return ImageDecoder.decodeBitmap(ImageDecoder.createSource(resolver, uri)) { decoder, info, _ ->
        // The list may be drawn in software, for a picture of the screen.
        decoder.allocator = ImageDecoder.ALLOCATOR_SOFTWARE
        decoder.setTargetSampleSize(sample(info.size.width, info.size.height, side))
      }
    }
    val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
    resolver.openInputStream(uri)?.use { BitmapFactory.decodeStream(it, null, bounds) }
    if (bounds.outWidth <= 0) return null
    val options = BitmapFactory.Options().apply { inSampleSize = sample(bounds.outWidth, bounds.outHeight, side) }
    val made = resolver.openInputStream(uri)?.use { BitmapFactory.decodeStream(it, null, options) } ?: return null
    val turn = resolver.openInputStream(uri)?.use {
      when (ExifInterface(it).getAttributeInt(ExifInterface.TAG_ORIENTATION, 0)) {
        ExifInterface.ORIENTATION_ROTATE_90 -> 90f
        ExifInterface.ORIENTATION_ROTATE_180 -> 180f
        ExifInterface.ORIENTATION_ROTATE_270 -> 270f
        else -> 0f
      }
    } ?: 0f
    if (turn == 0f) return made
    return Bitmap.createBitmap(made, 0, 0, made.width, made.height, Matrix().apply { setRotate(turn) }, true)
  }

  private fun sample(width: Int, height: Int, side: Int): Int {
    var n = 1
    while (min(width, height) / (n * 2) >= side) n *= 2
    return n
  }
}

/** Draws one file: the picture, or a card with its name and size. `changed` asks to be drawn again. */
class Thumb(private val stage: Stage, var file: ChatFile, private val changed: () -> Unit) {
  private val style = stage.style
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val image = Paint(Paint.ANTI_ALIAS_FLAG or Paint.FILTER_BITMAP_FLAG)
  private val name = TextPaint(style.factMedium.paint)
  private val fact = TextPaint(style.fact.paint)
  private val sign = Path()
  private val matrix = Matrix()
  private var wanted: String? = null
  private var bitmap: Bitmap? = null
  private var shader: BitmapShader? = null
  private var broken = false
  private var since = 0L

  private fun take(uri: String, side: Int) {
    if (wanted == uri) return
    wanted = uri
    broken = false
    val known = Pictures.known(uri, side)
    if (known != null) return show(known, 0L)
    Pictures.load(stage.context, uri, side) { made ->
      if (wanted != uri) return@load
      if (made == null) broken = true else show(made, SystemClock.uptimeMillis())
      changed()
    }
  }

  private fun show(made: Bitmap, at: Long) {
    bitmap = made
    shader = BitmapShader(made, Shader.TileMode.CLAMP, Shader.TileMode.CLAMP)
    since = at
  }

  /** `uri` null: it is still on its way. Empty: it could not be had, and then its name stands there. */
  fun draw(canvas: Canvas, box: RectF, radius: Float, ink: Int, uri: String?, bare: Boolean = false) {
    if (file.picture && !uri.isNullOrEmpty()) take(uri, max(box.width(), box.height()).roundToInt())
    val made = bitmap
    val light = when {
      made == null -> 0f
      since == 0L || !motionAllowed() -> 1f
      else -> ((SystemClock.uptimeMillis() - since) / 180f).coerceIn(0f, 1f)
    }
    if (light < 1f) {
      paint.style = Paint.Style.FILL
      paint.color = ink.faded(0.12f)
      canvas.drawRoundRect(box, radius, radius, paint)
    }
    if (made != null) {
      val scale = max(box.width() / made.width, box.height() / made.height)
      matrix.setScale(scale, scale)
      matrix.postTranslate(box.centerX() - made.width * scale / 2, box.centerY() - made.height * scale / 2)
      shader?.setLocalMatrix(matrix)
      image.shader = shader
      image.alpha = (255 * light).roundToInt()
      canvas.drawRoundRect(box, radius, radius, image)
      if (light < 1f) changed()
      return
    }
    if (file.picture && uri != "" && !broken) return
    words(canvas, box, ink, bare)
  }

  /** `bare`: something else stands where the sign of a document would. */
  private fun words(canvas: Canvas, box: RectF, ink: Int, bare: Boolean) {
    val pad = style.dp(12f)
    val high = style.dp(22f)
    val wide = high * 0.76f
    // A square has no room for a sign beside the name.
    val beside = box.width() > style.dp(140f)
    var x = box.left + pad
    if (beside) {
      if (!bare) document(canvas, x, box.centerY() - high / 2, wide, high, ink)
      x += wide + style.dp(10f)
    }
    val room = (box.right - pad - x).coerceAtLeast(0f)
    val size = stage.words.size(file.size)
    name.color = ink
    fact.color = ink.faded(0.8f)
    val lines = if (size.isEmpty()) 1 else 2
    var y = box.centerY() - style.fact.lineHeight * lines / 2f - name.ascent()
    canvas.drawText(TextUtils.ellipsize(file.name, name, room, TextUtils.TruncateAt.MIDDLE).toString(), x, y, name)
    if (size.isEmpty()) return
    y += style.fact.lineHeight
    canvas.drawText(TextUtils.ellipsize(size, fact, room, TextUtils.TruncateAt.END).toString(), x, y, fact)
  }

  private fun document(canvas: Canvas, x: Float, y: Float, w: Float, h: Float, ink: Int) {
    val fold = w * 0.38f
    sign.rewind()
    sign.moveTo(x + w - fold, y)
    sign.lineTo(x, y)
    sign.lineTo(x, y + h)
    sign.lineTo(x + w, y + h)
    sign.lineTo(x + w, y + fold)
    sign.lineTo(x + w - fold, y)
    sign.lineTo(x + w - fold, y + fold)
    sign.lineTo(x + w, y + fold)
    line(paint, ink, style.dp(1.5f))
    canvas.drawPath(sign, paint)
    paint.style = Paint.Style.FILL
  }
}

class ChatFileProvider : FileProvider()

/** Shows a file with the app the phone has for it; without one it is offered for sharing. */
fun openFile(context: Context, uri: String, name: String, type: String) {
  val from = Uri.parse(uri)
  val shared = if (from.scheme == "file") {
    val path = from.path ?: return
    runCatching {
      FileProvider.getUriForFile(context, context.packageName + ".karmaxchat.files", File(path), name)
    }.getOrNull() ?: return
  } else {
    from
  }
  val kind = type.ifEmpty { "application/octet-stream" }
  val view = Intent(Intent.ACTION_VIEW).setDataAndType(shared, kind)
    .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
  try {
    context.startActivity(view)
  } catch (_: ActivityNotFoundException) {
    val send = Intent(Intent.ACTION_SEND).setType(kind).putExtra(Intent.EXTRA_STREAM, shared)
      .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
    // The chooser passes the permission on only for what is in the clip.
    send.clipData = ClipData.newRawUri(name, shared)
    runCatching {
      context.startActivity(Intent.createChooser(send, name).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
    }
  }
}
