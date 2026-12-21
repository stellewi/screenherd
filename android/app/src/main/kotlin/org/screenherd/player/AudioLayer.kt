package org.screenherd.player

import android.app.Activity
import android.net.Uri
import android.os.Handler
import android.os.Looper
import androidx.annotation.OptIn
import androidx.media3.common.AudioAttributes
import androidx.media3.common.C
import androidx.media3.common.MediaItem
import androidx.media3.common.PlaybackException
import androidx.media3.common.Player
import androidx.media3.common.util.UnstableApi
import androidx.media3.exoplayer.ExoPlayer
import java.io.IOException
import kotlin.random.Random

/**
 * What the screen plays besides its picture: tracks from the server's library,
 * one after another and over again, or a stream from the internet. It goes on
 * while the picture changes. Tracks are downloaded first and played from the
 * device, so the music survives a network outage; a stream needs the network.
 */
@OptIn(UnstableApi::class)
class AudioLayer(
    private val activity: Activity,
    private val cache: MediaCache,
    private val base: String,
    private val token: String,
    private val title: String,
    tracks: List<MediaRef>,
    private val streamUrl: String,
    private val shuffle: Boolean,
    private var gain: Float,
    private val onNote: (String) -> Unit,
) {
    private val ui = Handler(Looper.getMainLooper())
    private val all = tracks.filter { it.kind == "audio" }.distinctBy { it.sha256 }
    private val have = HashSet<String>() // hashes of tracks that are on the device

    @Volatile private var released = false
    private var thread: Thread? = null
    private var player: ExoPlayer? = null
    private var loaded = 0
    private var trouble: String? = null

    private val retry = Runnable { if (streamUrl.isNotEmpty()) playStream() else restartTracks() }

    fun start() {
        val p = ExoPlayer.Builder(activity).build()
        player = p
        p.volume = gain
        // Not asking for audio focus: the picture's own player is silenced by the activity instead.
        p.setAudioAttributes(
            AudioAttributes.Builder().setUsage(C.USAGE_MEDIA).setContentType(C.AUDIO_CONTENT_TYPE_MUSIC).build(), false,
        )
        p.addListener(object : Player.Listener {
            override fun onIsPlayingChanged(isPlaying: Boolean) {
                if (released || !isPlaying || trouble == null) return
                trouble = null
                publish()
            }

            override fun onPlaybackStateChanged(state: Int) {
                // A stream that ends was cut off: connect again.
                if (!released && state == Player.STATE_ENDED && streamUrl.isNotEmpty()) again(3000)
            }

            override fun onPlayerError(error: PlaybackException) {
                if (released) return
                trouble = error.errorCodeName
                publish()
                if (streamUrl.isEmpty() && p.mediaItemCount > 1) {
                    // Leave out the track that failed and go on with the others.
                    p.removeMediaItem(p.currentMediaItemIndex)
                    p.prepare()
                    p.playWhenReady = true
                } else {
                    again(if (streamUrl.isEmpty()) 30000 else 10000)
                }
            }
        })
        if (streamUrl.isNotEmpty()) {
            cache.pin(OWNER, emptySet())
            playStream()
            publish()
            return
        }
        val keep = all.map { it.sha256 }.toSet()
        cache.pin(OWNER, keep)
        for (m in all) if (cache.has(m)) have.add(m.sha256)
        loadTracks()
        publish()
        if (have.size < all.size) {
            thread = Thread({ downloadLoop(keep) }, "screenherd-audio").also { it.start() }
        }
    }

    fun release() {
        released = true
        thread?.interrupt()
        ui.removeCallbacksAndMessages(null)
        player?.release()
        player = null
    }

    /** How loud the layer plays within the screen's volume, 0 to 1. */
    fun setGain(g: Float) {
        gain = g
        player?.volume = g
    }

    private fun again(afterMs: Long) {
        ui.removeCallbacks(retry)
        ui.postDelayed(retry, afterMs)
    }

    private fun publish() {
        var note = "audio: $title"
        when {
            streamUrl.isNotEmpty() -> {}
            all.isEmpty() -> note += " (no tracks)"
            have.size < all.size -> note += ", ${have.size}/${all.size} tracks"
        }
        trouble?.let { note += " ($it)" }
        onNote(note)
    }

    // ---------------------------------------------------------------- stream

    private fun playStream() {
        val p = player ?: return
        if (released) return
        p.stop()
        p.repeatMode = Player.REPEAT_MODE_OFF
        p.setMediaItem(MediaItem.fromUri(streamUrl))
        p.prepare()
        p.playWhenReady = true
    }

    // ---------------------------------------------------------------- tracks

    private fun loadTracks() {
        val p = player ?: return
        val ready = all.filter { it.sha256 in have }
        if (released || ready.isEmpty() || ready.size == loaded) return
        val first = loaded == 0
        for (m in ready) cache.touch(m)
        p.repeatMode = Player.REPEAT_MODE_ALL
        p.shuffleModeEnabled = shuffle
        p.setMediaItems(ready.map { MediaItem.fromUri(Uri.fromFile(cache.file(it))) }, first)
        // In random order the day should not always begin with the same track.
        if (first && shuffle && ready.size > 1) p.seekTo(Random.nextInt(ready.size), 0)
        loaded = ready.size
        p.prepare()
        p.playWhenReady = true
    }

    private fun restartTracks() {
        loaded = 0
        loadTracks()
    }

    private fun downloadLoop(keep: Set<String>) {
        while (!released) {
            val missing = all.filter { !cache.has(it) }
            if (missing.isEmpty()) return
            var failed = false
            for (m in missing) {
                if (released) return
                try {
                    if (!cache.makeRoom(m.size, keep)) throw IOException("not enough storage on this screen")
                    cache.download(base, token, m, { released }) {}
                    ui.post {
                        if (released) return@post
                        have.add(m.sha256)
                        if (have.size == all.size) trouble = null
                        publish()
                        loadTracks()
                    }
                } catch (e: IOException) {
                    if (released) return
                    failed = true
                    val why = "${m.name}: ${e.message ?: "download failed"}"
                    ui.post {
                        if (!released) {
                            trouble = why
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

    private companion object {
        const val OWNER = "audio"
    }
}
