package org.screenherd.player

import android.content.Context
import android.content.SharedPreferences

/** What the player remembers between runs. */
class Prefs(context: Context) {
    private val sp: SharedPreferences = context.getSharedPreferences("screenherd", Context.MODE_PRIVATE)

    var server: String?
        get() = sp.getString("server", null)
        set(v) = sp.edit().putString("server", v).apply()

    var token: String?
        get() = sp.getString("token", null)
        set(v) = sp.edit().putString("token", v).apply()

    var deviceUid: String?
        get() = sp.getString("uid", null)
        set(v) = sp.edit().putString("uid", v).apply()

    /**
     * What this installation calls itself to every server. It stays when the
     * server is forgotten, so a server that turned the screen away knows it again.
     */
    val installId: String
        get() = sp.getString("install", null) ?: java.util.UUID.randomUUID().toString().also {
            sp.edit().putString("install", it).apply()
        }

    /** The last state the server sent, replayed while the server is unreachable. */
    var lastState: String?
        get() = sp.getString("state", null)
        set(v) = sp.edit().putString("state", v).apply()

    var autostart: Boolean
        get() = sp.getBoolean("autostart", true)
        set(v) = sp.edit().putBoolean("autostart", v).apply()

    /** Forget the server; the screen must be adopted again. */
    fun disconnect() = sp.edit().remove("server").remove("token").remove("uid").remove("state").apply()
}
