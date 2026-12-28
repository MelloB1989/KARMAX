package expo.modules.karmaxfleet

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.ImageDecoder
import android.net.Uri
import android.os.Build
import android.media.ExifInterface
import android.graphics.Matrix
import expo.modules.kotlin.exception.CodedException
import expo.modules.kotlin.exception.Exceptions
import expo.modules.kotlin.functions.Coroutine
import expo.modules.kotlin.modules.Module
import expo.modules.kotlin.modules.ModuleDefinition
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.io.File
import java.io.InputStream
import java.security.MessageDigest
import kotlin.math.max

private class Unreadable : CodedException("The file cannot be read")

/** The contract is src/files/device.ts. */
class KarmaxFleetModule : Module() {
  private val context: Context
    get() = appContext.reactContext ?: throw Exceptions.ReactContextLost()

  override fun definition() = ModuleDefinition {
    Name("KarmaxFleet")

    AsyncFunction("sha256") Coroutine { uri: Uri ->
      withContext(Dispatchers.IO) { sha256(uri) }
    }

    AsyncFunction("shrink") Coroutine { from: Uri, to: Uri, side: Int, quality: Double ->
      withContext(Dispatchers.IO) { shrink(from, to, side, quality) }
    }
  }

  private fun open(uri: Uri): InputStream =
    context.contentResolver.openInputStream(uri) ?: throw Unreadable()

  private fun sha256(uri: Uri): String {
    val sum = MessageDigest.getInstance("SHA-256")
    open(uri).use { input ->
      val part = ByteArray(1 shl 18)
      while (true) {
        val n = input.read(part)
        if (n < 0) break
        sum.update(part, 0, n)
      }
    }
    return sum.digest().joinToString("") { "%02x".format(it) }
  }

  /**
   * A photo as a JPEG whose longer side is [side] at most, upright, and without what the
   * camera wrote into it, the place among it. False: it stays as it is.
   */
  private fun shrink(from: Uri, to: Uri, side: Int, quality: Double): Boolean {
    val facts = BitmapFactory.Options().apply { inJustDecodeBounds = true }
    open(from).use { BitmapFactory.decodeStream(it, null, facts) }
    val longest = max(facts.outWidth, facts.outHeight)
    if (longest <= 0) throw Unreadable()
    val type = facts.outMimeType ?: ""
    // One that may move stays as it is.
    if (type == "image/gif") return false
    if ((type == "image/png" || type == "image/webp") && longest <= side) return false

    val image = read(from, facts, side)
    // A JPEG has no holes: what one could see through is white.
    val whole = if (image.hasAlpha()) {
      Bitmap.createBitmap(image.width, image.height, Bitmap.Config.ARGB_8888).also {
        Canvas(it).apply {
          drawColor(Color.WHITE)
          drawBitmap(image, 0f, 0f, null)
        }
      }
    } else {
      image
    }
    val target = File(to.path ?: throw Unreadable())
    val written = target.outputStream().use { whole.compress(Bitmap.CompressFormat.JPEG, (quality * 100).toInt(), it) }
    if (whole !== image) whole.recycle()
    image.recycle()
    if (!written) throw Unreadable()
    return true
  }

  private fun read(from: Uri, facts: BitmapFactory.Options, side: Int): Bitmap {
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
      // This one turns the picture upright itself.
      return ImageDecoder.decodeBitmap(ImageDecoder.createSource(context.contentResolver, from)) { decoder, info, _ ->
        decoder.allocator = ImageDecoder.ALLOCATOR_SOFTWARE
        val part = side.toDouble() / max(info.size.width, info.size.height)
        if (part < 1) {
          decoder.setTargetSize(max(1, (info.size.width * part).toInt()), max(1, (info.size.height * part).toInt()))
        }
      }
    }
    var step = 1
    while (max(facts.outWidth, facts.outHeight) / (step * 2) >= side) step *= 2
    val options = BitmapFactory.Options().apply { inSampleSize = step }
    val raw = open(from).use { BitmapFactory.decodeStream(it, null, options) } ?: throw Unreadable()
    val turned = open(from).use {
      when (ExifInterface(it).getAttributeInt(ExifInterface.TAG_ORIENTATION, 1)) {
        3 -> 180f
        6 -> 90f
        8 -> 270f
        else -> 0f
      }
    }
    val part = minOf(1f, side.toFloat() / max(raw.width, raw.height))
    if (part == 1f && turned == 0f) return raw
    val matrix = Matrix().apply {
      postScale(part, part)
      postRotate(turned)
    }
    return Bitmap.createBitmap(raw, 0, 0, raw.width, raw.height, matrix, true).also { if (it !== raw) raw.recycle() }
  }
}
