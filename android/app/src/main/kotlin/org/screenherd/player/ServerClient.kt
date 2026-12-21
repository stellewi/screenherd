package org.screenherd.player

import org.json.JSONObject
import java.io.IOException
import java.net.HttpURLConnection
import java.net.URL

/** The Screenherd device protocol, version 1. See docs/protocol.md in the repository. */
class ServerClient(private val base: String) {

    class Unauthorized : IOException("the server does not know this device")
    class Blocked : IOException("the server has blocked this device")

    @Volatile
    private var current: HttpURLConnection? = null

    /** Ends a sync that is waiting, so the next one (with fresh status) starts at once. */
    fun interrupt() {
        current?.disconnect()
    }

    fun isScreenherd(): Boolean = try {
        val c = open("/healthz", 6000, 6000)
        c.responseCode == 200 && c.inputStream.bufferedReader().use { it.readText() }.trim() == "ok"
    } catch (e: IOException) {
        false
    }

    /** Returns the device uid and its token. */
    fun register(info: Map<String, String>): Pair<String, String> {
        val r = post("/api/v1/devices/register", JSONObject(info), null, 10000)
        return r.getString("device_uid") to r.getString("token")
    }

    fun sync(token: String, rev: String, waitSeconds: Int, state: String, detail: String): JSONObject {
        val body = JSONObject()
            .put("rev", rev)
            .put("wait", waitSeconds)
            .put("app_version", BuildConfig.VERSION_NAME) // so the server notices an updated player
            .put("status", JSONObject().put("state", state).put("detail", detail))
        return post("/api/v1/device/sync", body, token, (waitSeconds + 15) * 1000)
    }

    private fun open(path: String, connectMs: Int, readMs: Int): HttpURLConnection {
        val c = URL(base + path).openConnection() as HttpURLConnection
        c.connectTimeout = connectMs
        c.readTimeout = readMs
        c.useCaches = false
        return c
    }

    private fun post(path: String, body: JSONObject, token: String?, readMs: Int): JSONObject {
        val c = open(path, 8000, readMs)
        current = c
        try {
            c.requestMethod = "POST"
            c.doOutput = true
            c.setRequestProperty("Content-Type", "application/json")
            if (token != null) c.setRequestProperty("Authorization", "Bearer $token")
            c.outputStream.use { it.write(body.toString().toByteArray()) }
            val code = c.responseCode
            if (code == 401) throw Unauthorized()
            if (code == 403 && token == null) throw Blocked() // only registering is answered so
            if (code != 200) throw IOException("HTTP $code")
            return JSONObject(c.inputStream.bufferedReader().use { it.readText() })
        } catch (e: org.json.JSONException) {
            throw IOException("unexpected answer from the server", e)
        } finally {
            current = null
            c.disconnect()
        }
    }

    companion object {
        /** Accepts "10.0.0.5:8088", "tv.example.com" or a full URL and returns a base URL. */
        fun normalize(input: String): String? {
            var s = input.trim().trimEnd('/')
            if (s.isEmpty() || s.contains(' ')) return null
            if (!s.startsWith("http://") && !s.startsWith("https://")) s = "http://$s"
            return try {
                val u = URL(s)
                if (u.host.isNullOrEmpty()) null else s
            } catch (e: java.net.MalformedURLException) {
                null
            }
        }
    }
}
