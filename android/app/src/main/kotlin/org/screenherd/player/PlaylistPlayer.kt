package org.screenherd.player

import android.app.Activity
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Color
import android.graphics.Matrix
import android.media.ExifInterface
import android.net.Uri
import android.os.Handler
import android.os.Looper
import android.view.ViewGroup
import android.widget.FrameLayout
import android.widget.ImageView
import androidx.annotation.OptIn
import androidx.media3.common.MediaItem
import androidx.media3.common.PlaybackException
import androidx.media3.common.Player
import androidx.media3.common.util.UnstableApi
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.ui.PlayerView
import java.io.File
import java.io.IOException
import java.util.concurrent.Executors

/**
 * Plays a playlist: videos and pictures one after another, over and over,
 * optionally with background music. Files are downloaded to the device first
 * and played from there; what is already downloaded plays while the rest arrives.
 */
@OptIn(UnstableApi::class)
class PlaylistPlayer(
    private val activity: Activity,
    private val container: FrameLayout,
    private val cache: MediaCache,
    private val base: String,
    private val token: String,
    private val items: List<MediaRef>,
    private val music: List<MediaRef>,
    private val silent: Boolean, // something else provides the sound: the videos are muted
    private var gain: Float,     // how loud the playlist plays within the screen's volume, 0 to 1
    private val onStatus: (state: String, detail: String, chip: String?) -> Unit,
) {
    private val ui = Handler(Looper.getMainLooper())
    private val decoder = Executors.newSingleThreadExecutor()
    private val all = (items + music).distinctBy { it.sha256 }
    private val have = HashSet<String>()    // hashes of files that are on the device
    private val broken = HashSet<String>()  // files this device could not play

    @Volatile private var released = false
    private var thread: Thread? = null

    private lateinit var videoView: PlayerView
    private lateinit var imageLayer: FrameLayout
    private lateinit var imageA: ImageView
    private lateinit var imageB: ImageView
    private var front: ImageView? = null
    private var video: ExoPlayer? = null
    private var audio: ExoPlayer? = null
    private var musicLoaded = 0

    private var index = -1
    private var showing: MediaRef? = null
    private var downloadPercent = -1
    private var downloadError: String? = null

    private val advance = Runnable { next() }
    private val forgive = Runnable {
        broken.clear()
        next()
    }

    fun start() {
        val match = ViewGroup.LayoutParams.MATCH_PARENT
        videoView = PlayerView(activity).apply {
            useController = false
            setShutterBackgroundColor(Color.BLACK)
            setKeepContentOnPlayerReset(true) // no black flash between two videos
            isFocusable = false
        }
        container.addView(videoView, ViewGroup.LayoutParams(match, match))
        imageLayer = FrameLayout(activity).apply {
            setBackgroundColor(Color.BLACK)
            alpha = 0f
        }
        imageA = newImageView()
        imageB = newImageView()
        imageLayer.addView(imageA, ViewGroup.LayoutParams(match, match))
        imageLayer.addView(imageB, ViewGroup.LayoutParams(match, match))
        container.addView(imageLayer, ViewGroup.LayoutParams(match, match))

        val p = ExoPlayer.Builder(activity).build()
        videoView.player = p
        video = p
        p.addListener(object : Player.Listener {
            override fun onPlaybackStateChanged(state: Int) {
                if (!released && state == Player.STATE_ENDED && showing?.kind == "video") next()
            }

            override fun onRenderedFirstFrame() {
                if (!released && showing?.kind == "video") hideImages()
            }

            override fun onPlayerError(error: PlaybackException) {
                val m = showing
                if (released || m == null || m.kind != "video") return
                broken.add(m.sha256)
                downloadError = "${m.name}: ${error.errorCodeName}"
                ui.removeCallbacks(advance)
                ui.postDelayed(advance, 1000)
            }
        })

        val keep = all.map { it.sha256 }.toSet()
        cache.pin(OWNER, keep)
        cache.prune(keep)
        for (m in all) if (cache.has(m)) have.add(m.sha256)
        publish()
        next()
        startMusic()
        if (have.size < all.size) {
            thread = Thread({ downloadLoop(keep) }, "screenherd-download").also { it.start() }
        }
    }

    /** Sets how loud the playlist plays within the screen's volume. */
    fun setGain(g: Float) {
        gain = g
        audio?.volume = g
        if (showing?.kind == "video") video?.volume = videoVolume()
    }

    private fun videoVolume() = if (silent || music.isNotEmpty()) 0f else gain // background music replaces the video's own sound

    fun release() {
        released = true
        thread?.interrupt()
        ui.removeCallbacks(advance)
        ui.removeCallbacks(forgive)
        decoder.shutdownNow()
        video?.release()
        video = null
        audio?.release()
        audio = null
        for (v in arrayOf(imageA, imageB)) {
            v.animate().cancel()
            v.setImageDrawable(null)
        }
    }

    private fun newImageView() = ImageView(activity).apply {
        scaleType = ImageView.ScaleType.FIT_CENTER
        setBackgroundColor(Color.BLACK)
        alpha = 0f
    }

    // ---------------------------------------------------------------- status

    private fun publish() {
        val got = all.count { it.sha256 in have }
        val state = when {
            showing != null -> "playing"
            downloadError != null -> "error"
            else -> "loading"
        }
        var detail = if (got < all.size) "playlist, $got/${all.size} files" else "playlist, ${items.size} items"
        downloadError?.let { detail += " · $it" }
        // Nothing covers the picture once something plays; until then say what is going on.
        val chip = when {
            showing != null -> null
            got < all.size && downloadPercent >= 0 ->
                activity.getString(R.string.status_downloading, got + 1, all.size, downloadPercent)
            downloadError != null -> activity.getString(R.string.status_download_failed)
            else -> activity.getString(R.string.status_loading)
        }
        onStatus(state, detail, chip)
    }

    // ---------------------------------------------------------------- downloads

    private fun downloadLoop(keep: Set<String>) {
        while (!released) {
            val missing = all.filter { !cache.has(it) }
            if (missing.isEmpty()) return
            var failed = false
            for (m in missing) {
                if (released) return
                try {
                    if (!cache.makeRoom(m.size, keep)) throw IOException("not enough storage on this screen")
                    var last = -1
                    cache.download(base, token, m, { released }) { got ->
                        val pct = (got * 100 / m.size).toInt()
                        if (pct != last) {
                            last = pct
                            ui.post {
                                if (!released) {
                                    downloadPercent = pct
                                    if (showing == null) publish()
                                }
                            }
                        }
                    }
                    ui.post { if (!released) downloaded(m) }
                } catch (e: IOException) {
                    if (released) return
                    failed = true
                    val why = "${m.name}: ${e.message ?: "download failed"}"
                    ui.post {
                        if (!released) {
                            downloadPercent = -1
                            downloadError = why
                            publish()
                        }
                    }
                }
            }
            if (failed) {
                try { Thread.sleep(15000) } catch (e: InterruptedException) { return }
            }
        }
    }

    private fun downloaded(m: MediaRef) {
        have.add(m.sha256)
        downloadPercent = -1
        if (all.all { it.sha256 in have }) downloadError = null
        publish()
        if (m.kind == "audio") startMusic() else if (showing == null) next()
    }

    // ---------------------------------------------------------------- sequence

    private fun playable(m: MediaRef) = m.sha256 in have && m.sha256 !in broken

    private fun next() {
        if (released) return
        ui.removeCallbacks(advance)
        val n = items.size
        for (step in 1..n) {
            val i = (index + step).mod(n)
            if (playable(items[i])) {
                show(i)
                return
            }
        }
        showing = null
        if (items.any { it.sha256 in broken }) {
            // Everything on the device failed to play. Try again in a while.
            ui.removeCallbacks(forgive)
            ui.postDelayed(forgive, 30000)
        }
        publish()
    }

    private fun show(i: Int) {
        val m = items[i]
        val same = showing != null && index == i
        index = i
        cache.touch(m)
        if (m.kind == "image") {
            if (same && front != null) { // a one-picture playlist: it simply stays
                ui.postDelayed(advance, m.seconds * 1000L)
                return
            }
            showImage(m, i)
        } else {
            showVideo(m)
        }
    }

    private fun showVideo(m: MediaRef) {
        val p = video ?: return
        showing = m
        p.volume = videoVolume()
        p.repeatMode = if (items.size == 1) Player.REPEAT_MODE_ONE else Player.REPEAT_MODE_OFF
        p.setMediaItem(MediaItem.fromUri(Uri.fromFile(cache.file(m))))
        p.prepare()
        p.playWhenReady = true
        publish()
    }

    private fun showImage(m: MediaRef, i: Int) {
        val w = container.width.takeIf { it > 0 } ?: activity.resources.displayMetrics.widthPixels
        val h = container.height.takeIf { it > 0 } ?: activity.resources.displayMetrics.heightPixels
        val file = cache.file(m)
        decoder.execute {
            val bmp = decode(file, w, h)
            ui.post {
                if (released || index != i) {
                    bmp?.recycle()
                    return@post
                }
                if (bmp == null) {
                    broken.add(m.sha256)
                    downloadError = "${m.name}: cannot be decoded"
                    ui.postDelayed(advance, 1000)
                    return@post
                }
                showing = m
                display(bmp)
                publish()
                ui.postDelayed(advance, m.seconds * 1000L)
            }
        }
    }

    /** Fades the new picture in over whatever is showing. */
    private fun display(bmp: Bitmap) {
        val old = front
        val incoming = if (old === imageA) imageB else imageA
        incoming.animate().cancel()
        incoming.setImageBitmap(bmp)
        incoming.alpha = 0f
        incoming.bringToFront()
        imageLayer.animate().alpha(1f).setDuration(FADE).start()
        incoming.animate().alpha(1f).setDuration(FADE).withEndAction {
            if (old != null && old !== front) clear(old)
            if (showing?.kind == "image") video?.stop() // the picture covers the video now; free the decoder
        }.start()
        front = incoming
    }

    private fun hideImages() {
        val old = front ?: return
        front = null
        imageLayer.animate().alpha(0f).setDuration(FADE / 2).withEndAction {
            if (front == null) clear(old)
        }.start()
    }

    private fun clear(v: ImageView) {
        v.animate().cancel()
        v.alpha = 0f
        v.setImageDrawable(null) // the bitmap is left to the garbage collector: a late frame may still draw it
    }

    private fun decode(f: File, maxW: Int, maxH: Int): Bitmap? = try {
        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeFile(f.path, bounds)
        var sample = 1
        // Halve while the picture would still fill the screen: a 48-megapixel photo must not be loaded whole.
        while (bounds.outWidth / (sample * 2) >= maxW || bounds.outHeight / (sample * 2) >= maxH) sample *= 2
        val bmp = BitmapFactory.decodeFile(f.path, BitmapFactory.Options().apply { inSampleSize = sample })
        if (bmp == null) null else upright(bmp, f)
    } catch (e: OutOfMemoryError) {
        null
    }

    /** Turns a photo the way its EXIF data says; phones store them sideways. */
    private fun upright(bmp: Bitmap, f: File): Bitmap {
        val degrees = try {
            when (ExifInterface(f.path).getAttributeInt(ExifInterface.TAG_ORIENTATION, ExifInterface.ORIENTATION_NORMAL)) {
                ExifInterface.ORIENTATION_ROTATE_90 -> 90f
                ExifInterface.ORIENTATION_ROTATE_180 -> 180f
                ExifInterface.ORIENTATION_ROTATE_270 -> 270f
                else -> 0f
            }
        } catch (e: IOException) {
            0f
        }
        if (degrees == 0f) return bmp
        val turned = Bitmap.createBitmap(bmp, 0, 0, bmp.width, bmp.height, Matrix().apply { postRotate(degrees) }, true)
        if (turned !== bmp) bmp.recycle()
        return turned
    }

    // ---------------------------------------------------------------- music

    private fun startMusic() {
        val ready = music.filter { it.sha256 in have }
        if (released || ready.isEmpty() || ready.size == musicLoaded) return
        val p = audio ?: ExoPlayer.Builder(activity).build().also { created ->
            audio = created
            created.volume = gain
            created.repeatMode = Player.REPEAT_MODE_ALL
            created.addListener(object : Player.Listener {
                override fun onPlayerError(error: PlaybackException) {
                    if (released) return
                    // Leave out the track that failed and go on with the others.
                    if (created.mediaItemCount > 1) {
                        created.removeMediaItem(created.currentMediaItemIndex)
                        created.prepare()
                    }
                }
            })
        }
        p.setMediaItems(ready.map { MediaItem.fromUri(Uri.fromFile(cache.file(it))) }, musicLoaded == 0)
        musicLoaded = ready.size
        p.prepare()
        p.playWhenReady = true
    }

    private companion object {
        const val OWNER = "playlist"
        const val FADE = 600L
    }
}
