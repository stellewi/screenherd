package org.screenherd.player

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.graphics.PixelFormat
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import android.view.View
import android.view.WindowManager

/**
 * Opens the player after the TV has booted.
 *
 * Android 10 and later do not let an app start an activity from the background
 * unless it has a visible window. With the "display over other apps" permission
 * the receiver shows a 1x1 invisible window for a moment, which makes the start
 * allowed. Without that permission the start is attempted anyway; it works on
 * older Android versions and on devices that exempt the app.
 */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val prefs = Prefs(context)
        if (!prefs.autostart || prefs.server == null) return
        val app = context.applicationContext
        val pending = goAsync()
        val handler = Handler(Looper.getMainLooper())
        var overlay: View? = null
        val wm = app.getSystemService(Context.WINDOW_SERVICE) as WindowManager
        if (Build.VERSION.SDK_INT >= 26 && Settings.canDrawOverlays(app)) {
            try {
                val v = View(app)
                wm.addView(v, WindowManager.LayoutParams(1, 1,
                    WindowManager.LayoutParams.TYPE_APPLICATION_OVERLAY,
                    WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE or WindowManager.LayoutParams.FLAG_NOT_TOUCHABLE,
                    PixelFormat.TRANSLUCENT))
                overlay = v
            } catch (e: RuntimeException) {
                overlay = null
            }
        }
        // Give the launcher a moment to settle, or it comes back on top of the player.
        handler.postDelayed({
            try {
                app.startActivity(Intent(app, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
            } catch (e: RuntimeException) {
                // Background start refused; the user opens the player by hand.
            }
            handler.postDelayed({
                overlay?.let { try { wm.removeView(it) } catch (e: RuntimeException) { } }
                pending.finish()
            }, 1500)
        }, 8000)
    }
}
