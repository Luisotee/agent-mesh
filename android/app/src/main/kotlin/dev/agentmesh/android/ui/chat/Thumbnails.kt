package dev.agentmesh.android.ui.chat

import android.graphics.BitmapFactory
import android.graphics.ImageDecoder
import android.os.Build
import android.util.LruCache
import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.chat.isImagePath
import dev.agentmesh.android.net.ApiException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.nio.ByteBuffer
import java.util.Collections

/**
 * The small pictures of attached images, by their path on the host. Images attached on this device are kept immediately;
 * images sent from another device or before a restart are fetched lazily via `GetAttachment` (`fetch`). The desktop's
 * `keepThumb` / `fetchThumb`.
 */
object Thumbnails {
    private const val PX = 96
    private const val MAX_MISSED = 200
    private val kept = LruCache<String, ImageBitmap>(40)
    private val missed: MutableSet<String> = Collections.synchronizedSet(LinkedHashSet())
    private val pending = HashMap<String, CompletableDeferred<ImageBitmap?>>()

    fun of(path: String): ImageBitmap? = kept.get(path)

    /** Decodes an image small and keeps it; bytes that are no image keep nothing. Off the main thread. */
    fun keep(path: String, bytes: ByteArray): ImageBitmap? {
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
        }.getOrNull() ?: return null
        val image = bitmap.asImageBitmap()
        synchronized(missed) { missed.removeAll { it.endsWith("\u0000$path") } }
        kept.put(path, image)
        return image
    }

    private fun rememberMiss(key: String) {
        synchronized(missed) {
            missed.remove(key)
            missed.add(key)
            if (missed.size > MAX_MISSED) {
                val it = missed.iterator()
                if (it.hasNext()) {
                    it.next()
                    it.remove()
                }
            }
        }
    }

    /**
     * Fetches an image from the host on [Dispatchers.IO], decodes and caches it. Concurrent callers for the same
     * agent+path share one RPC; failed/refused paths are remembered so non-attachment paths do not retry on every frame.
     */
    suspend fun fetch(agentKey: String, path: String, load: suspend (String) -> ByteArray?): ImageBitmap? {
        kept.get(path)?.let { return it }
        if (!isImagePath(path)) return null
        val key = "$agentKey\u0000$path"
        if (synchronized(missed) { key in missed }) return null
        val (deferred, owner) = synchronized(pending) {
            pending[key]?.let { it to false } ?: CompletableDeferred<ImageBitmap?>().also { pending[key] = it } to true
        }
        if (!owner) return deferred.await()
        var result: ImageBitmap? = null
        try {
            result = withContext(Dispatchers.IO) {
                val bytes = try {
                    load(path)
                } catch (e: CancellationException) {
                    throw e
                } catch (_: ApiException) {
                    rememberMiss(key)
                    return@withContext null
                } catch (_: Exception) {
                    return@withContext null
                }
                when {
                    bytes == null -> null
                    bytes.isEmpty() -> { rememberMiss(key); null }
                    else -> keep(path, bytes).also { if (it == null) rememberMiss(key) }
                }
            }
        } finally {
            synchronized(pending) { pending.remove(key) }
            deferred.complete(result)
        }
        return result
    }
}

/** An attached image in its chip, loaded from the local cache or fetched lazily from the host when [fetch] is given. */
@Composable
fun Thumbnail(
    path: String,
    modifier: Modifier = Modifier,
    agentKey: String = "",
    fetch: (suspend (String) -> ByteArray?)? = null,
) {
    var picture by remember(path) { mutableStateOf(Thumbnails.of(path)) }
    val canFetch = fetch != null
    LaunchedEffect(agentKey, path, canFetch) {
        if (picture == null && fetch != null && isImagePath(path)) {
            picture = Thumbnails.fetch(agentKey, path, fetch)
        }
    }
    val img = picture ?: return
    Image(img, null, modifier.size(32.dp).clip(RoundedCornerShape(8.dp)).testTag("thumbnail"), contentScale = ContentScale.Crop)
}
