package dev.agentmesh.android.ui.chat

import android.graphics.BitmapFactory
import android.graphics.ImageDecoder
import android.os.Build
import android.util.LruCache
import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import java.nio.ByteBuffer

/**
 * The small pictures of the images this app attached, by their path on the host (the host's files are never fetched back,
 * so an image sent from elsewhere, or before a restart, stays a text chip). The desktop's `keepThumb`.
 */
object Thumbnails {
    private const val PX = 96
    private val kept = LruCache<String, ImageBitmap>(40)

    fun of(path: String): ImageBitmap? = kept.get(path)

    /** Decodes an image small and keeps it; bytes that are no image keep nothing. Off the main thread. */
    fun keep(path: String, bytes: ByteArray) {
        val bitmap = runCatching {
            if (Build.VERSION.SDK_INT >= 28) {
                // ImageDecoder turns a photo the way its EXIF says.
                ImageDecoder.decodeBitmap(ImageDecoder.createSource(ByteBuffer.wrap(bytes))) { decoder, info, _ ->
                    decoder.setTargetSampleSize(maxOf(1, minOf(info.size.width, info.size.height) / PX))
                    decoder.allocator = ImageDecoder.ALLOCATOR_SOFTWARE
                }
            } else {
                val size = BitmapFactory.Options().apply { inJustDecodeBounds = true }
                BitmapFactory.decodeByteArray(bytes, 0, bytes.size, size)
                val options = BitmapFactory.Options().apply { inSampleSize = maxOf(1, minOf(size.outWidth, size.outHeight) / PX) }
                BitmapFactory.decodeByteArray(bytes, 0, bytes.size, options)
            }
        }.getOrNull() ?: return
        kept.put(path, bitmap.asImageBitmap())
    }
}

/** An attached image in its chip, when this app has its picture. */
@Composable
fun Thumbnail(path: String, modifier: Modifier = Modifier) {
    val picture = Thumbnails.of(path) ?: return
    Image(picture, null, modifier.size(32.dp).clip(RoundedCornerShape(8.dp)).testTag("thumbnail"), contentScale = ContentScale.Crop)
}
