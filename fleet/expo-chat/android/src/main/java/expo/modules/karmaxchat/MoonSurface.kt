package expo.modules.karmaxchat

import android.annotation.SuppressLint
import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.net.Uri
import android.os.Handler
import android.os.Looper
import java.net.URL
import java.util.concurrent.CopyOnWriteArraySet
import kotlin.concurrent.thread

/**
 * The picture an app gives the moon for its surface: `theme.moon.picture`. Only how opaque
 * it is counts, and only that is kept. It is read once, away from the main thread, and all
 * moons share it. Until it is there they are not drawn. When it cannot be read, or takes
 * longer than [PATIENCE], they are the computed ones.
 */
class MoonSurface private constructor(private val uri: String, val light: Bitmap) {
  companion object {
    /** One app has one moon: only the last picture is kept. */
    @Volatile
    private var latest: MoonSurface? = null
    private var reading: String? = null

    /** It could not be read, or takes long: nobody waits for it. */
    private var late: String? = null
    private const val PATIENCE = 500L
    private val main = Handler(Looper.getMainLooper())

    /** Told on the main thread when a picture is there that was not before, and when one is not waited for any more. */
    val listeners = CopyOnWriteArraySet<() -> Unit>()

    fun at(uri: String?): MoonSurface? = latest?.takeIf { it.uri == uri }

    /** On the main thread. It will be there in a moment: until then no moon is drawn. */
    fun coming(uri: String?) = uri != null && reading == uri && late != uri

    private fun giveUp(uri: String) {
      late = uri
      listeners.forEach { it() }
    }

    /** On the main thread. `side`: how large it is drawn at most, in pixels. */
    fun read(context: Context, uri: String, side: Int) {
      if (at(uri) != null || reading == uri) return
      reading = uri
      main.postDelayed({ if (coming(uri)) giveUp(uri) }, PATIENCE)
      val app = context.applicationContext
      thread(name = "karmax-chat-moon") {
        val light = runCatching { light(app, uri, side) }.getOrNull()
        main.post {
          // Another one may have been asked for in the meantime.
          if (reading != uri) return@post
          reading = null
          if (light == null) return@post giveUp(uri)
          late = null
          latest = MoonSurface(uri, light)
          listeners.forEach { it() }
        }
      }
    }

    // In a release build React Native names a picture of the bundle, instead of giving its place.
    @SuppressLint("DiscouragedApi")
    private fun light(context: Context, uri: String, side: Int): Bitmap? {
      val plain = BitmapFactory.Options().apply { inScaled = false }
      val scheme = Uri.parse(uri).scheme
      val whole = when (scheme) {
        null -> if (uri.startsWith("/")) {
          BitmapFactory.decodeFile(uri, plain)
        } else {
          val id = context.resources.getIdentifier(uri, "drawable", context.packageName)
          if (id == 0) null else BitmapFactory.decodeResource(context.resources, id, plain)
        }
        "http", "https" -> URL(uri).openStream().use { BitmapFactory.decodeStream(it, null, plain) }
        else -> context.contentResolver.openInputStream(Uri.parse(uri))?.use { BitmapFactory.decodeStream(it, null, plain) }
      } ?: return null
      // Without transparency it says nothing about the light.
      if (whole.width != whole.height || !whole.hasAlpha()) return null
      val drawn = if (whole.width > side) Bitmap.createScaledBitmap(whole, side, side, true) else whole
      // The small moon would glitter without the smaller levels.
      return drawn.extractAlpha().apply { setHasMipMap(true) }
    }
  }
}
