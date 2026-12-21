package org.screenherd.player

import android.annotation.SuppressLint
import android.app.Activity
import android.app.AlertDialog
import android.graphics.Color
import android.media.AudioManager
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.view.KeyEvent
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputMethodManager
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.TextView
import androidx.annotation.OptIn
import androidx.media3.common.MediaItem
import androidx.media3.common.PlaybackException
import androidx.media3.common.Player
import androidx.media3.common.VideoSize
import androidx.media3.common.util.UnstableApi
import androidx.media3.exoplayer.DefaultLoadControl
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.exoplayer.rtsp.RtspMediaSource
import androidx.media3.exoplayer.source.DefaultMediaSourceFactory
import androidx.media3.ui.PlayerView
import org.json.JSONObject
import java.io.IOException

/**
 * The whole player: asks for the server address once, shows the pairing code
 * until an administrator adopts the screen, then shows whatever the server says.
 */
@OptIn(UnstableApi::class)
class MainActivity : Activity() {

    private lateinit var prefs: Prefs
    private val ui = Handler(Looper.getMainLooper())

    private lateinit var content: FrameLayout
    private lateinit var idle: View
    private lateinit var idleName: TextView
    private lateinit var idleNote: TextView
    private lateinit var setup: View
    private lateinit var setupAddress: EditText
    private lateinit var setupMessage: TextView
    private lateinit var pairing: View
    private lateinit var pairCode: TextView
    private lateinit var pairInfo: TextView
    private lateinit var status: TextView

    private var client: ServerClient? = null
    private var syncThread: Thread? = null

    @Volatile private var running = false
    @Volatile private var rev = ""
    @Volatile private var reportState = "idle"
    @Volatile private var reportDetail = ""
    @Volatile private var reportDirty = false

    private var shownKey = ""          // what the content area currently shows
    private var player: ExoPlayer? = null
    private var webView: WebView? = null
    private var playlist: PlaylistPlayer? = null
    private val cache by lazy { MediaCache(this) }
    private var streamUrl = ""
    private var audio: AudioLayer? = null // what plays besides the picture
    private var audioKey = ""
    private var audioNote = ""
    private var volume = UNSET            // the volume the server asked for and that was applied
    private var volumeNote = ""
    private var gain = 1f                 // how loud the players play within the screen's volume
    private var contentState = "idle"
    private var contentDetail = ""
    private var offline = false
    private var chip: String? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_main)
        prefs = Prefs(this)
        content = findViewById(R.id.content)
        idle = findViewById(R.id.idle)
        idleName = findViewById(R.id.idle_name)
        idleNote = findViewById(R.id.idle_note)
        setup = findViewById(R.id.setup)
        setupAddress = findViewById(R.id.setup_address)
        setupMessage = findViewById(R.id.setup_message)
        pairing = findViewById(R.id.pairing)
        pairCode = findViewById(R.id.pair_code)
        pairInfo = findViewById(R.id.pair_info)
        status = findViewById(R.id.status)

        findViewById<Button>(R.id.setup_connect).setOnClickListener { connect() }
        setupAddress.setOnEditorActionListener { _, action, _ ->
            if (action == EditorInfo.IME_ACTION_GO) { connect(); true } else false
        }
        findViewById<Button>(R.id.pair_change).setOnClickListener { confirmDisconnect() }
    }

    override fun onStart() {
        super.onStart()
        hideSystemBars()
        begin()
    }

    override fun onStop() {
        super.onStop()
        stopSync()
        releaseContent()
        releaseAudio()
        shownKey = "" // so the content is set up again when the player returns to the front
        volume = UNSET // and the volume applied again
    }

    @Suppress("DEPRECATION")
    private fun hideSystemBars() {
        window.decorView.systemUiVisibility = View.SYSTEM_UI_FLAG_FULLSCREEN or
            View.SYSTEM_UI_FLAG_HIDE_NAVIGATION or View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY or
            View.SYSTEM_UI_FLAG_LAYOUT_FULLSCREEN or View.SYSTEM_UI_FLAG_LAYOUT_HIDE_NAVIGATION
    }

    // ---------------------------------------------------------------- start-up

    private fun begin() {
        val server = prefs.server
        if (server == null) {
            show(setup)
            setupAddress.requestFocus()
            return
        }
        val saved = prefs.lastState?.let { runCatching { JSONObject(it) }.getOrNull() }
        if (saved != null) applyState(saved) else showPairing("")
        startSync(ServerClient(server))
    }

    private fun connect() {
        val url = ServerClient.normalize(setupAddress.text.toString())
        if (url == null) {
            setupMessage.setText(R.string.setup_empty)
            return
        }
        setupMessage.setText(R.string.setup_connecting)
        Thread {
            val ok = ServerClient(url).isScreenherd()
            ui.post {
                if (isFinishing || prefs.server != null) return@post
                if (ok) {
                    setupMessage.text = ""
                    prefs.server = url
                    begin()
                } else {
                    setupMessage.setText(R.string.setup_failed)
                }
            }
        }.start()
    }

    /** The server will not have this screen: forget it and ask for a server again, saying why. */
    private fun turnedAway(blocked: Boolean) {
        val host = prefs.server?.substringAfter("://") ?: ""
        forgetServer()
        begin()
        setupMessage.text = getString(if (blocked) R.string.setup_blocked else R.string.setup_rejected, host)
    }

    private fun forgetServer() {
        stopSync()
        releaseContent()
        releaseAudio()
        prefs.disconnect()
        cache.clear()
        rev = ""
        shownKey = ""
    }

    private fun confirmDisconnect() {
        AlertDialog.Builder(this)
            .setTitle(R.string.menu_disconnect)
            .setMessage(R.string.disconnect_confirm)
            .setPositiveButton(R.string.menu_disconnect) { _, _ ->
                forgetServer()
                setupMessage.text = ""
                begin()
            }
            .setNegativeButton(R.string.menu_close, null)
            .show()
    }

    // ---------------------------------------------------------------- talking to the server

    private fun startSync(c: ServerClient) {
        stopSync()
        client = c
        running = true
        syncThread = Thread({ syncLoop(c) }, "screenherd-sync").also { it.start() }
    }

    private fun stopSync() {
        running = false
        client?.interrupt()
        syncThread?.interrupt()
        syncThread = null
        client = null
    }

    private fun syncLoop(c: ServerClient) {
        var failures = 0
        while (running && client === c) {
            try {
                var token = prefs.token
                if (token == null) {
                    val (uid, fresh) = c.register(deviceInfo() + ("install_id" to prefs.installId))
                    prefs.deviceUid = uid
                    prefs.token = fresh
                    token = fresh
                    rev = ""
                }
                reportDirty = false
                // After a failure ask without waiting, so "server unreachable" clears at once.
                val st = c.sync(token, rev, if (failures > 0) 0 else 25, reportState, reportDetail)
                failures = 0
                val turned = st.optString("status")
                if (turned == "rejected" || turned == "blocked") {
                    ui.post { if (client === c) turnedAway(turned == "blocked") }
                    return
                }
                val newRev = st.optString("rev")
                ui.post {
                    if (client !== c) return@post
                    setOffline(false)
                    if (newRev != rev) {
                        rev = newRev
                        prefs.lastState = st.toString()
                        applyState(st)
                    }
                }
            } catch (e: ServerClient.Blocked) {
                ui.post { if (client === c) turnedAway(true) }
                return
            } catch (e: ServerClient.Unauthorized) {
                // Removed on the server: start over as a new, unadopted screen.
                prefs.token = null
                prefs.lastState = null
                rev = ""
            } catch (e: IOException) {
                if (!running || client !== c) return
                if (reportDirty) continue // we ended the wait ourselves to send fresh status
                failures++
                if (failures >= 2) ui.post { if (client === c) setOffline(true) }
                try { Thread.sleep(5000) } catch (ie: InterruptedException) { return }
            }
        }
    }

    /** What the content area tells the server about itself. */
    private fun report(state: String, detail: String) {
        contentState = state
        contentDetail = detail
        pushReport()
    }

    /** Sends the status at once when it changed: the picture, then the audio, then the volume. */
    private fun pushReport() {
        val detail = listOf(contentDetail, audioNote, volumeNote).filter { it.isNotEmpty() }.joinToString(" · ")
        if (contentState == reportState && detail == reportDetail) return
        reportState = contentState
        reportDetail = detail
        reportDirty = true
        client?.interrupt()
    }

    private fun deviceInfo(): Map<String, String> {
        val m = resources.displayMetrics
        return mapOf(
            "platform" to "android",
            "model" to Build.MODEL,
            "manufacturer" to Build.MANUFACTURER,
            "os_version" to Build.VERSION.RELEASE,
            "app_version" to BuildConfig.VERSION_NAME,
            "resolution" to "${maxOf(m.widthPixels, m.heightPixels)}x${minOf(m.widthPixels, m.heightPixels)}",
        )
    }

    private fun hideKeyboard() {
        setupAddress.clearFocus()
        val imm = getSystemService(INPUT_METHOD_SERVICE) as InputMethodManager
        imm.hideSoftInputFromWindow(setupAddress.windowToken, 0)
    }

    // ---------------------------------------------------------------- what is on screen

    private fun show(panel: View?) {
        if (panel !== setup) hideKeyboard()
        for (v in arrayOf(setup, pairing, idle)) v.visibility = if (v === panel) View.VISIBLE else View.GONE
        content.visibility = if (panel == null) View.VISIBLE else View.GONE
    }

    private fun applyState(st: JSONObject) {
        if (st.optString("status") != "adopted") {
            showPairing(st.optString("pairing_code"))
            return
        }
        val name = st.optString("name")
        applyVolume(if (st.has("volume")) st.optInt("volume", UNSET).coerceIn(UNSET, 100) else UNSET)
        applyAudio(st.optJSONObject("audio")) // first: the content has to know whether to keep quiet
        val c = st.optJSONObject("content")
        val type = c?.optString("type") ?: "blank"
        val url = c?.optString("url") ?: ""
        val key = "$type|$url|$name|${c?.optJSONArray("items")}|${c?.optJSONArray("audio")}|${audio != null}"
        if (key == shownKey) return
        shownKey = key
        when (type) {
            "stream" -> playStream(url)
            "web" -> showWeb(url)
            "playlist" -> playPlaylist(name, c!!)
            "blank" -> showIdle(name, getString(R.string.idle_waiting), "idle", "")
            else -> showIdle(name, getString(R.string.status_unsupported), "error", "unsupported content type: $type")
        }
    }

    private fun showPairing(code: String) {
        releaseContent()
        releaseAudio()
        shownKey = ""
        pairCode.text = when {
            code.length == 6 -> code.substring(0, 3) + "-" + code.substring(3)
            code.isEmpty() -> "··· ···"
            else -> code
        }
        pairInfo.text = getString(R.string.pair_server, prefs.server ?: "") + "\n" +
            getString(R.string.pair_device, prefs.deviceUid ?: "…")
        show(pairing)
        report("idle", "waiting for adoption")
    }

    private fun showIdle(name: String, note: String, state: String, detail: String) {
        releaseContent()
        idleName.text = name
        idleNote.text = note
        show(idle)
        report(state, detail)
    }

    private fun setOffline(on: Boolean) {
        if (offline == on) return
        offline = on
        renderChip()
    }

    private fun setChip(text: String?) {
        chip = text
        renderChip()
    }

    private fun renderChip() {
        val text = chip ?: if (offline) getString(R.string.status_offline) else null
        status.text = text ?: ""
        status.visibility = if (text == null) View.GONE else View.VISIBLE
    }

    private fun releaseContent() {
        ui.removeCallbacks(retryStream)
        ui.removeCallbacks(retryWeb)
        player?.release()
        player = null
        playlist?.release()
        playlist = null
        webView?.let { it.stopLoading(); it.destroy() }
        webView = null
        content.removeAllViews()
        setChip(null)
    }

    // ---------------------------------------------------------------- audio and volume

    private fun applyAudio(a: JSONObject?) {
        val key = a?.toString() ?: ""
        if (key == audioKey) return
        releaseAudio()
        val server = prefs.server
        val token = prefs.token
        if (a == null || server == null || token == null) return
        audioKey = key
        val layer = AudioLayer(
            this, cache, server, token, a.optString("title"), MediaRef.list(a.optJSONArray("items")),
            a.optString("url"), a.optBoolean("shuffle"), gain,
        ) { note ->
            if (audio != null) {
                audioNote = note
                pushReport()
            }
        }
        audio = layer
        layer.start()
    }

    private fun releaseAudio() {
        audio?.release()
        audio = null
        audioKey = ""
        cache.pin("audio", emptySet())
        if (audioNote.isNotEmpty()) {
            audioNote = ""
            pushReport()
        }
    }

    /**
     * Makes the screen as loud as the server says, 0 to 100. Where the device
     * lets an app set its volume that is the TV's own volume; a level between
     * two of its steps, or a device with a fixed volume, is made up for by
     * turning the players down. Without a volume from the server nothing is touched.
     */
    private fun applyVolume(v: Int) {
        if (v == volume) return
        volume = v
        gain = 1f
        volumeNote = ""
        if (v >= 0) {
            val am = getSystemService(AUDIO_SERVICE) as AudioManager
            var system = false
            if (!am.isVolumeFixed) {
                try {
                    val max = am.getStreamMaxVolume(AudioManager.STREAM_MUSIC)
                    val exact = v * max / 100f
                    val step = Math.ceil(exact.toDouble()).toInt().coerceIn(0, max)
                    if (v > 0) am.adjustStreamVolume(AudioManager.STREAM_MUSIC, AudioManager.ADJUST_UNMUTE, 0)
                    am.setStreamVolume(AudioManager.STREAM_MUSIC, step, 0)
                    if (am.getStreamVolume(AudioManager.STREAM_MUSIC) == step) {
                        system = true
                        if (step > 0) gain = (exact / step).coerceIn(0f, 1f)
                    }
                } catch (e: SecurityException) {
                    // the device keeps its volume to itself
                }
            }
            if (!system) gain = v / 100f
            volumeNote = "volume $v%" + if (system) "" else " (players only)"
        }
        applyGain()
        pushReport()
    }

    private fun applyGain() {
        player?.volume = if (audio != null) 0f else gain
        playlist?.setGain(gain)
        audio?.setGain(gain)
    }

    // ---------------------------------------------------------------- live stream

    private val retryStream = Runnable { player?.let { startStream(it) } }

    private fun playStream(url: String) {
        releaseContent()
        streamUrl = url
        val view = PlayerView(this)
        view.useController = false
        view.setShutterBackgroundColor(Color.BLACK)
        view.isFocusable = false
        content.addView(view, ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
        // Small buffers: this is a live picture, not a film.
        val load = DefaultLoadControl.Builder().setBufferDurationsMs(1000, 4000, 500, 1000).build()
        val p = ExoPlayer.Builder(this).setLoadControl(load).build()
        p.volume = if (audio != null) 0f else gain // audio assigned by the server replaces the stream's own sound
        view.player = p
        player = p
        p.addListener(object : Player.Listener {
            override fun onPlaybackStateChanged(state: Int) {
                if (player !== p) return
                when (state) {
                    Player.STATE_BUFFERING -> {
                        setChip(getString(R.string.status_loading))
                        report("loading", "")
                        // A stream that never gets going is restarted.
                        ui.removeCallbacks(retryStream)
                        ui.postDelayed(retryStream, 20000)
                    }
                    Player.STATE_READY -> {
                        ui.removeCallbacks(retryStream)
                        setChip(null)
                        val s = p.videoSize
                        report("playing", if (s.width > 0) "${s.width}x${s.height}" else "")
                    }
                    Player.STATE_ENDED -> {
                        ui.removeCallbacks(retryStream)
                        ui.postDelayed(retryStream, 3000)
                    }
                    else -> {}
                }
            }

            override fun onVideoSizeChanged(videoSize: VideoSize) {
                if (player === p && p.playbackState == Player.STATE_READY && videoSize.width > 0) {
                    report("playing", "${videoSize.width}x${videoSize.height}")
                }
            }

            override fun onPlayerError(error: PlaybackException) {
                if (player !== p) return
                setChip(getString(R.string.status_retry))
                report("error", error.errorCodeName)
                ui.removeCallbacks(retryStream)
                ui.postDelayed(retryStream, 5000)
            }
        })
        show(null)
        startStream(p)
    }

    private fun startStream(p: ExoPlayer) {
        val item = MediaItem.fromUri(streamUrl)
        val source = if (streamUrl.startsWith("rtsp")) {
            // TCP from the start: UDP rarely passes NAT and the fallback costs seconds.
            RtspMediaSource.Factory().setForceUseRtpTcp(true).setTimeoutMs(10000).createMediaSource(item)
        } else {
            DefaultMediaSourceFactory(this).createMediaSource(item)
        }
        p.stop()
        p.setMediaSource(source)
        p.prepare()
        p.playWhenReady = true
    }

    // ---------------------------------------------------------------- playlist

    private fun playPlaylist(name: String, c: JSONObject) {
        releaseContent()
        val items = MediaRef.list(c.optJSONArray("items")).filter { it.kind == "video" || it.kind == "image" }
        // Audio assigned by the server takes the place of the playlist's own music.
        val music = if (audio != null) emptyList() else MediaRef.list(c.optJSONArray("audio"))
        val server = prefs.server
        val token = prefs.token
        if (items.isEmpty() || server == null || token == null) {
            showIdle(name, getString(R.string.playlist_empty), "idle", "empty playlist")
            return
        }
        show(null)
        val p = PlaylistPlayer(this, content, cache, server, token, items, music, audio != null, gain) { state, detail, chipText ->
            if (playlist != null) {
                setChip(chipText)
                report(state, detail)
            }
        }
        playlist = p
        p.start()
    }

    // ---------------------------------------------------------------- web page

    private val retryWeb = Runnable { webView?.reload() }

    @SuppressLint("SetJavaScriptEnabled")
    private fun showWeb(url: String) {
        releaseContent()
        val w = try {
            WebView(this)
        } catch (e: RuntimeException) {
            showIdle("", getString(R.string.status_unsupported), "error", "no WebView on this device")
            return
        }
        webView = w
        w.setBackgroundColor(Color.BLACK)
        w.isFocusable = false
        w.settings.javaScriptEnabled = true
        w.settings.domStorageEnabled = true
        w.settings.mediaPlaybackRequiresUserGesture = false
        w.settings.loadWithOverviewMode = true
        w.settings.useWideViewPort = true
        w.webViewClient = object : WebViewClient() {
            private var failed = false

            override fun onPageStarted(view: WebView, url: String, favicon: android.graphics.Bitmap?) {
                failed = false
            }

            override fun onPageFinished(view: WebView, url: String) {
                if (webView !== w || failed) return
                setChip(null)
                report("playing", "web page")
            }

            override fun onReceivedError(view: WebView, request: WebResourceRequest, error: WebResourceError) {
                if (webView !== w || !request.isForMainFrame) return
                failed = true
                setChip(getString(R.string.status_retry))
                report("error", error.description?.toString() ?: "page failed to load")
                ui.removeCallbacks(retryWeb)
                ui.postDelayed(retryWeb, 15000)
            }
        }
        content.addView(w, ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
        show(null)
        setChip(getString(R.string.status_loading))
        report("loading", "")
        w.loadUrl(url)
    }

    // ---------------------------------------------------------------- remote control

    override fun onKeyDown(keyCode: Int, event: KeyEvent): Boolean {
        if (setup.visibility == View.VISIBLE || pairing.visibility == View.VISIBLE) {
            return super.onKeyDown(keyCode, event)
        }
        when (keyCode) {
            KeyEvent.KEYCODE_MENU, KeyEvent.KEYCODE_BACK, KeyEvent.KEYCODE_SETTINGS -> {
                showMenu()
                return true
            }
            KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.KEYCODE_ENTER -> {
                if (event.repeatCount > 0) {
                    if (event.repeatCount == 1) showMenu()
                    return true
                }
            }
        }
        return super.onKeyDown(keyCode, event)
    }

    @Deprecated("Deprecated in Java")
    override fun onBackPressed() {
        if (setup.visibility == View.VISIBLE || pairing.visibility == View.VISIBLE) {
            @Suppress("DEPRECATION") super.onBackPressed()
        } else {
            showMenu()
        }
    }

    private fun showMenu() {
        val items = arrayOf(
            getString(if (prefs.autostart) R.string.menu_autostart_on else R.string.menu_autostart_off),
            getString(R.string.menu_disconnect),
            getString(R.string.menu_exit),
            getString(R.string.menu_close),
        )
        AlertDialog.Builder(this)
            .setTitle(getString(R.string.menu_title, BuildConfig.VERSION_NAME) + " · " + (prefs.deviceUid ?: ""))
            .setItems(items) { _, which ->
                when (which) {
                    0 -> { prefs.autostart = !prefs.autostart; showMenu() }
                    1 -> confirmDisconnect()
                    2 -> finish()
                }
            }
            .show()
    }

    private companion object {
        const val UNSET = -1 // no volume from the server
    }
}
